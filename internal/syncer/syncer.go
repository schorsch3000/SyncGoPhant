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
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/helper"
	"github.com/schorsch3000/SyncGoPhant/internal/ignore"
	"github.com/schorsch3000/SyncGoPhant/internal/merge"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/scan"
	"github.com/schorsch3000/SyncGoPhant/internal/state"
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
	Quiet    bool // reports: summary only, no list of handled paths

	opts    Options
	histDir string
	in      *bufio.Reader

	lintOnce sync.Once
	lint     string

	// Shards overrides manifest.shards (watch mode uses 1 for small scopes).
	Shards int
	// GitHash makes RemoteTree ask for git blob ids (sgp snapshot).
	GitHash bool
	// Annotate adds journal authors and locks to plan reasons (status etc.).
	Annotate bool

	locks    map[string]remote.Lock
	lockUser string

	infoOnce sync.Once
	info     *remote.Info
	infoErr  error
	server   *serverCache

	versionMu sync.Mutex
	versionOK bool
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
	m, err := p.Matcher()
	if err != nil {
		return nil, err
	}
	s := &Syncer{
		P: p, C: c, State: st, Ignore: m,
		Out: os.Stdout, Err: os.Stderr, In: os.Stdin,
		server: loadServerCache(p.Path("server.json")),
	}
	c.Check = s.checkVersion
	switch p.Config.Transfer.Request {
	case "multipart":
		c.Multipart = true
	case "raw":
	default:
		c.Multipart = s.server.RequestMode == "multipart"
	}
	return s, nil
}

func (s *Syncer) reader() *bufio.Reader {
	if s.in == nil {
		s.in = bufio.NewReader(s.In)
	}
	return s.in
}

// Info returns server info. It is cached in .sgp/server.json for a few
// minutes, so quick commands don't pay an extra round trip.
func (s *Syncer) Info(ctx context.Context) (*remote.Info, error) {
	s.infoOnce.Do(func() {
		if s.server.Info != nil && time.Since(s.server.Fetched) < infoTTL {
			s.info = s.server.Info
			return
		}
		s.info, s.infoErr = s.C.Info(ctx)
		if s.infoErr == nil {
			s.server.Info, s.server.Fetched = s.info, time.Now()
			s.server.save()
		}
	})
	return s.info, s.infoErr
}

// FreshInfo fetches server info, bypassing the cache.
func (s *Syncer) FreshInfo(ctx context.Context) (*remote.Info, error) {
	s.server.Info = nil
	s.infoOnce = sync.Once{}
	return s.Info(ctx)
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
	s.status("scanning local files")
	local, err := scan.Local(s.P.Root, s.Ignore, s.State, scope)
	if err != nil {
		s.status("")
		return nil, err
	}
	if len(local.Errors) > 0 {
		s.status("")
	}
	for _, e := range local.Errors {
		fmt.Fprintf(s.Err, "warning: %v\n", e)
	}
	s.refreshMtimes(local.Tree)
	rt, err := s.RemoteTree(ctx, scope, local.IgnoredDirs)
	s.status("")
	if err != nil {
		return nil, err
	}
	pl := plan.Build(s.State.Snapshot(), local.Tree, rt, scope)
	s.applyModes(pl)
	s.locks = nil
	if s.Annotate {
		s.annotate(ctx, pl)
	}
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
	if err := s.checkVersion(ctx); err != nil {
		return nil, err
	}
	prefixes := minimalPrefixes(scope)
	shards := s.P.Config.Manifest.Shards
	if s.Shards > 0 {
		shards = s.Shards
	}
	type part struct {
		prefixes []string
		shard    int
	}
	var parts []part
	for i := 0; i < shards; i++ {
		parts = append(parts, part{prefixes, i})
	}
	var mu sync.Mutex
	all := map[string]remote.Entry{}
	mp := s.newManifestProgress(scope)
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
				if plan.Scope(pt.prefixes).Contains(e) && !slices.Contains(pt.prefixes, e) {
					excl = append(excl, e)
				}
			}
			errs[i] = s.C.Manifest(ctx, remote.ManifestOptions{Prefixes: pt.prefixes, Exclude: excl, Shard: pt.shard, Shards: shards, GitHash: s.GitHash},
				func(e remote.Entry) error {
					mu.Lock()
					all[e.Path] = e
					mp.update(len(all))
					mu.Unlock()
					return nil
				})
		}()
	}
	wg.Wait()
	s.status("")
	for _, err := range errs {
		var re *remote.Error
		if errors.As(err, &re) && re.Code == "version" {
			// The helper changed since the info was cached: one clear error
			// instead of one per shard.
			if info, ierr := s.FreshInfo(ctx); ierr == nil && info.HelperVersion != helper.Version {
				return nil, &VersionError{Helper: info.HelperVersion, Sgp: helper.Version}
			}
			return nil, err
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if len(scope) == 0 {
		s.cacheManifest(all)
	}
	return s.toTree(all, scope), nil
}

// status shows a transient one-line status on a terminal; "" clears it.
func (s *Syncer) status(msg string) {
	if !s.Progress {
		return
	}
	if msg == "" {
		fmt.Fprint(s.Err, "\r\x1b[K")
		return
	}
	fmt.Fprintf(s.Err, "\r%s\x1b[K", msg)
}

// manifestProgress reports manifest entries received. The expected count
// comes from the cached manifest of the last full run.
type manifestProgress struct {
	s        *Syncer
	start    time.Time
	last     time.Time
	expected int
}

func (s *Syncer) newManifestProgress(scope plan.Scope) *manifestProgress {
	mp := &manifestProgress{s: s, start: time.Now()}
	if !s.Progress {
		return mp
	}
	if b, err := os.ReadFile(filepath.Join(s.P.Path("cache"), "manifest.json")); err == nil {
		all := map[string]json.RawMessage{}
		if json.Unmarshal(b, &all) == nil {
			for p := range all {
				if scope.Contains(p) {
					mp.expected++
				}
			}
		}
	}
	s.status("fetching remote manifest")
	return mp
}

// update is called with the lock held by the caller.
func (mp *manifestProgress) update(n int) {
	if !mp.s.Progress {
		return
	}
	now := time.Now()
	if now.Sub(mp.last) < progressRedraw {
		return
	}
	mp.last = now
	msg := fmt.Sprintf("fetching remote manifest: %d entries", n)
	if mp.expected > 0 {
		msg = fmt.Sprintf("fetching remote manifest: %d/~%d entries", n, mp.expected)
		frac := float64(n) / float64(mp.expected)
		if el := now.Sub(mp.start); el > 2*time.Second && frac > 0 && frac < 1 {
			msg += ", ~" + formatETA(time.Duration(float64(el)*(1-frac)/frac)) + " left"
		}
	}
	mp.s.status(msg)
}

// toTree converts manifest entries into a plan tree, applying scope and
// ignore rules.
func (s *Syncer) toTree(all map[string]remote.Entry, scope plan.Scope) plan.Tree {
	tree := plan.Tree{}
	for p, e := range all {
		if !scope.Contains(p) || s.Ignore.Ignored(p, e.Type == "d") {
			continue
		}
		pe := plan.Entry{Size: e.Size, Mtime: e.Mtime, Hash: e.Hash, Mode: e.Mode, GitHash: e.GitHash}
		switch e.Type {
		case "f":
			pe.Type = plan.File
		case "d":
			pe.Type = plan.Dir
		case "l":
			pe.Type = plan.Symlink
			pe.Target = e.Target // empty with a helper before 0.3.0: skipped by the planner
		case "e":
			// Kept as "other": never planned as a deletion on the other side.
			fmt.Fprintf(s.Err, "warning: remote file not readable by the helper: %s\n", p)
			pe.Type = plan.Other
		default:
			pe.Type = plan.Other
		}
		tree[p] = pe
	}
	return tree
}

// CachedTree returns the remote tree from the last full manifest, if any.
func (s *Syncer) CachedTree(scope plan.Scope) (plan.Tree, error) {
	b, err := os.ReadFile(filepath.Join(s.P.Path("cache"), "manifest.json"))
	if err != nil {
		return nil, err
	}
	all := map[string]remote.Entry{}
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	return s.toTree(all, scope), nil
}

// AnalyzeQuick is Analyze for interactive helpers like completion: if the
// remote manifest can't be fetched before ctx expires, the cached one is
// used. fresh reports whether the remote data is current.
func (s *Syncer) AnalyzeQuick(ctx context.Context, scope plan.Scope) (an *Analysis, fresh bool, err error) {
	local, err := scan.Local(s.P.Root, s.Ignore, s.State, scope)
	if err != nil {
		return nil, false, err
	}
	rt, err := s.RemoteTree(ctx, scope, local.IgnoredDirs)
	fresh = err == nil
	if err != nil {
		if rt, err = s.CachedTree(scope); err != nil {
			rt = plan.Tree{}
		}
	}
	pl := plan.Build(s.State.Snapshot(), local.Tree, rt, scope)
	s.applyModes(pl)
	return &Analysis{Plan: pl, Local: local, Remote: rt, Scope: scope}, fresh, nil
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

// minimalPrefixes removes scope entries contained in others; an empty scope
// becomes the root.
func minimalPrefixes(scope plan.Scope) []string {
	if len(scope) == 0 {
		return []string{""}
	}
	sorted := slices.Clone([]string(scope))
	sort.Strings(sorted)
	var out []string
	for _, p := range sorted {
		if p == "" {
			return []string{""}
		}
		if len(out) > 0 && (plan.Scope{out[len(out)-1]}).Contains(p) {
			continue
		}
		out = append(out, p)
	}
	return out
}
