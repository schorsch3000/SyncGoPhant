// Package syncer ties local scan, remote manifest, planner and transfers
// together.
package syncer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"syncgophant/internal/ignore"
	"syncgophant/internal/merge"
	"syncgophant/internal/plan"
	"syncgophant/internal/project"
	"syncgophant/internal/remote"
	"syncgophant/internal/scan"
	"syncgophant/internal/state"
)

// Syncer operates on one working copy.
type Syncer struct {
	P        *project.Project
	C        *remote.Client
	State    *state.State
	Ignore   *ignore.Matcher
	Out      io.Writer // results
	Err      io.Writer // progress, warnings
	In       io.Reader // confirmation answers
	TTY      bool      // In is interactive: deletes can be confirmed
	Progress bool      // Err is a terminal: show progress
	Verbose  bool

	opts    Options
	histDir string
	in      *bufio.Reader

	infoOnce sync.Once
	info     *remote.Info
	infoErr  error
}

// Open prepares a syncer for p.
func Open(p *project.Project) (*Syncer, error) {
	c, err := p.Client()
	if err != nil {
		return nil, err
	}
	st, err := state.Load(p.Path("state.json"))
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	if st.RemoteRoot == "" {
		st.RemoteRoot = p.Config.Remote.Root
	} else if st.RemoteRoot != p.Config.Remote.Root {
		return nil, fmt.Errorf("remote.root changed from %q to %q; the sync state no longer matches (remove %s to start over)",
			st.RemoteRoot, p.Config.Remote.Root, p.Path("state.json"))
	}
	return &Syncer{
		P: p, C: c, State: st, Ignore: ignore.New(p.Root),
		Out: os.Stdout, Err: os.Stderr, In: os.Stdin,
	}, nil
}

func (s *Syncer) reader() *bufio.Reader {
	if s.in == nil {
		s.in = bufio.NewReader(s.In)
	}
	return s.in
}

// Info returns server info, fetched once per run.
func (s *Syncer) Info(ctx context.Context) (*remote.Info, error) {
	s.infoOnce.Do(func() { s.info, s.infoErr = s.C.Info(ctx) })
	return s.info, s.infoErr
}

// Scope computes the effective scope from user paths and config include.
func (s *Syncer) Scope(args []string) (plan.Scope, error) {
	inc := s.P.Config.Include
	if len(args) == 0 {
		args = []string{""}
	}
	if len(inc) == 0 {
		if len(args) == 1 && args[0] == "" {
			return nil, nil
		}
		return args, nil
	}
	var out plan.Scope
	for _, a := range args {
		for _, i := range inc {
			switch {
			case plan.Scope{i}.Contains(a):
				out = append(out, a)
			case a == "" || plan.Scope{a}.Contains(i):
				out = append(out, i)
			}
		}
	}
	if out == nil {
		return nil, fmt.Errorf("%s: outside of the configured include paths (%s)",
			strings.Join(args, ", "), strings.Join(inc, ", "))
	}
	return out, nil
}

// Analysis is the result of comparing both sides.
type Analysis struct {
	Plan   *plan.Plan
	Local  *scan.Result
	Remote plan.Tree
	Scope  plan.Scope
}

// Analyze scans both sides and builds the plan.
func (s *Syncer) Analyze(ctx context.Context, scope plan.Scope) (*Analysis, error) {
	local, err := scan.Local(s.P.Root, s.Ignore, s.State, scope)
	if err != nil {
		return nil, err
	}
	for _, e := range local.Errors {
		fmt.Fprintf(s.Err, "warning: %v\n", e)
	}
	s.refreshMtimes(local.Tree)
	rt, err := s.RemoteTree(ctx, scope, local.IgnoredDirs)
	if err != nil {
		return nil, err
	}
	pl := plan.Build(s.State.Snapshot(), local.Tree, rt, scope)
	for i, a := range pl.Actions {
		if a.Kind == plan.Push && a.Local.Size <= maxBaseSize {
			if b, err := os.ReadFile(s.P.Abs(a.Path)); err == nil && merge.HasMarkers(b) {
				pl.Actions[i].Reason += ", contains conflict markers!"
			}
		}
	}
	return &Analysis{Plan: pl, Local: local, Remote: rt, Scope: scope}, nil
}

// RemoteTree fetches the remote manifest for scope, filtered by the ignore
// rules. exclude lists directories the helper should not walk.
func (s *Syncer) RemoteTree(ctx context.Context, scope plan.Scope, exclude []string) (plan.Tree, error) {
	prefixes := []string(scope)
	if len(prefixes) == 0 {
		prefixes = []string{""}
	}
	shards := s.P.Config.Manifest.Shards
	type part struct {
		prefix string
		shard  int
	}
	var parts []part
	for _, p := range prefixes {
		for i := 0; i < shards; i++ {
			parts = append(parts, part{p, i})
		}
	}
	var mu sync.Mutex
	tree := plan.Tree{}
	all := map[string]remote.Entry{}
	errs := make([]error, len(parts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(s.P.Config.Transfer.Workers, shards))
	for i, pt := range parts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var excl []string
			for _, e := range exclude {
				if (plan.Scope{pt.prefix}).Contains(e) && e != pt.prefix {
					excl = append(excl, e)
				}
			}
			errs[i] = s.C.Manifest(ctx, remote.ManifestOptions{Prefix: pt.prefix, Exclude: excl, Shard: pt.shard, Shards: shards},
				func(e remote.Entry) error {
					mu.Lock()
					all[e.Path] = e
					mu.Unlock()
					return nil
				})
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	for p, e := range all {
		if !scope.Contains(p) || s.Ignore.Ignored(p, e.Type == "d") {
			continue
		}
		pe := plan.Entry{Size: e.Size, Mtime: e.Mtime, Hash: e.Hash, Mode: e.Mode}
		switch e.Type {
		case "f":
			pe.Type = plan.File
		case "d":
			pe.Type = plan.Dir
		case "l":
			pe.Type = plan.Symlink
		case "e":
			fmt.Fprintf(s.Err, "warning: remote file not readable by the helper: %s\n", p)
			continue
		default:
			pe.Type = plan.Other
		}
		tree[p] = pe
	}
	s.cacheManifest(all)
	return tree, nil
}

// cacheManifest stores the last remote listing (used for offline views and completion).
func (s *Syncer) cacheManifest(all map[string]remote.Entry) {
	dir := s.P.Path("cache")
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	b, err := json.Marshal(all)
	if err == nil {
		project.WriteFileAtomic(filepath.Join(dir, "manifest.json"), b, 0o644)
	}
}

// basePath is where the last-synced content of rel is kept.
func (s *Syncer) basePath(rel string) string {
	return filepath.Join(s.P.Dir, "base", filepath.FromSlash(rel))
}

// maxBaseSize limits base copies; bigger files can't be merged sensibly anyway.
const maxBaseSize = 8 << 20

// storeBase keeps a copy of text content for 3-way merges. It reports
// whether a copy was stored.
func (s *Syncer) storeBase(rel string, data []byte) bool {
	bp := s.basePath(rel)
	if len(data) > maxBaseSize || !scan.IsText(data) {
		os.Remove(bp)
		return false
	}
	if err := os.MkdirAll(filepath.Dir(bp), 0o755); err != nil {
		return false
	}
	return project.WriteFileAtomic(bp, data, 0o644) == nil
}

func (s *Syncer) storeBaseFromFile(rel string) bool {
	abs := s.P.Abs(rel)
	st, err := os.Stat(abs)
	if err != nil || st.Size() > maxBaseSize {
		os.Remove(s.basePath(rel))
		return false
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return false
	}
	return s.storeBase(rel, b)
}

func (s *Syncer) removeBase(rel string) {
	bp := s.basePath(rel)
	os.Remove(bp)
	// Remove empty parent dirs inside base/.
	root := filepath.Join(s.P.Dir, "base")
	for d := filepath.Dir(bp); d != root && strings.HasPrefix(d, root); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			break
		}
	}
}

// refreshMtimes stores local mtimes of unchanged files whose mtime was
// unknown or outdated in the state (e.g. dropped as racy), so the next scan
// can skip hashing them.
func (s *Syncer) refreshMtimes(t plan.Tree) {
	dirty := false
	for p, e := range t {
		if e.Type != plan.File || state.Racy(e.Mtime) {
			continue
		}
		f := s.State.Get(p)
		if f == nil || f.IsDir() || f.Hash != e.Hash || f.LocalMtime == e.Mtime {
			continue
		}
		f.LocalMtime, f.Size = e.Mtime, e.Size
		s.State.Set(p, f)
		dirty = true
	}
	if dirty {
		s.State.Save()
	}
}
