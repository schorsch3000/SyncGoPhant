// Package snapshot commits the remote state into a bare git repository,
// without a local copy: changed files stream from the helper straight into
// git fast-import, unchanged ones are found by comparing git blob ids the
// helper computes on request.
package snapshot

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/gitx"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

// Options configure a snapshot run; zero values take the config's
// snapshot section and its defaults.
type Options struct {
	Repo        string
	Branch      string
	Author      string // "Name <email>"
	EmptyDirs   bool
	Placeholder string
	Push        string
	MaxLines    int
	RetryDelay  time.Duration
	Init        bool // create the repository if it doesn't exist
	DryRun      bool // compute the commit (no download), don't write it
}

// Defaults returns the options from the project config.
func Defaults(p *project.Project) (Options, error) {
	c := p.Config.Snapshot
	o := Options{
		Repo: c.Repo, Branch: c.Branch, Author: c.Author, EmptyDirs: true, Placeholder: c.Placeholder,
		Push: c.Push, MaxLines: c.MaxLines, RetryDelay: 5 * time.Second,
	}
	if c.EmptyDirs != nil {
		o.EmptyDirs = *c.EmptyDirs
	}
	if c.RetryDelay != "" {
		d, err := time.ParseDuration(c.RetryDelay)
		if err != nil {
			return o, fmt.Errorf("snapshot.retry_delay: %w", err)
		}
		o.RetryDelay = d
	}
	return o, nil
}

func (o *Options) fill(p *project.Project) error {
	if o.Repo == "" {
		return fmt.Errorf("no repository: set snapshot.repo in %s or use --git", p.ConfigPath())
	}
	if !filepath.IsAbs(o.Repo) {
		o.Repo = filepath.Join(p.Root, o.Repo)
	}
	if o.Branch == "" {
		o.Branch = "main"
	}
	if o.Placeholder == "" {
		o.Placeholder = ".gitkeep"
	}
	if strings.Contains(o.Placeholder, "/") {
		return fmt.Errorf("snapshot.placeholder must be a file name, not %q", o.Placeholder)
	}
	if o.MaxLines <= 0 {
		o.MaxLines = 1000
	}
	if o.Author == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "localhost"
		}
		o.Author = "sgp snapshot <sgp@" + host + ">"
	}
	return nil
}

// Result of a run.
type Result struct {
	Commit  string // new commit, "" if nothing changed (or dry run)
	Subject string
	Body    []string
	Failed  []string // files that kept changing while being downloaded (their old version is kept)
}

// Changed reports whether there was something to commit.
func (r *Result) Changed() bool { return r.Subject != "" }

var authorRe = regexp.MustCompile(`^\s*(.*?)\s*<([^<>]+)>\s*$`)

// want is the desired content of one path.
type want struct {
	mode        string
	hash        string
	inline      []byte // symlink target or placeholder
	download    bool   // regular file to fetch
	size        int64
	placeholder bool
}

// Run takes one snapshot.
func Run(ctx context.Context, s *syncer.Syncer, o Options) (*Result, error) {
	if err := o.fill(s.P); err != nil {
		return nil, err
	}
	m := authorRe.FindStringSubmatch(o.Author)
	if m == nil {
		return nil, fmt.Errorf("snapshot author %q: expected \"Name <email>\"", o.Author)
	}
	name, email := m[1], m[2]

	repo, err := gitx.Open(o.Repo)
	if err != nil && o.Init {
		repo, err = gitx.InitBare(o.Repo, o.Branch)
	}
	if err != nil {
		return nil, err
	}
	unlock, err := repo.Lock("sgp-snapshot.lock")
	if err != nil {
		return nil, err
	}
	defer unlock()

	head, err := repo.Head(o.Branch)
	if err != nil {
		return nil, err
	}
	current, err := repo.Tree(head)
	if err != nil {
		return nil, err
	}

	scope, err := s.Scope(nil)
	if err != nil {
		return nil, err
	}
	s.GitHash = true
	tree, err := s.RemoteTree(ctx, scope, nil)
	if err != nil {
		return nil, err
	}

	desired := desiredTree(tree, current, o)
	lines, changes := diff(desired, current, o)
	res := &Result{}
	if len(changes) == 0 {
		return res, nil
	}

	when := time.Now()
	if o.DryRun {
		res.Subject, res.Body = Message(when, lines, o.MaxLines)
		return res, nil
	}

	im, err := repo.Import()
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			im.Close(true)
		}
	}()

	marks, retry, err := fetch(ctx, s, im, desired, changes)
	if err != nil {
		return nil, err
	}
	if len(retry) > 0 {
		failed, err := refetch(ctx, s, im, o, desired, current, retry, marks)
		if err != nil {
			return nil, err
		}
		res.Failed = failed
		lines, changes = diff(desired, current, o)
		if len(changes) == 0 {
			return res, nil
		}
	}

	res.Subject, res.Body = Message(when, lines, o.MaxLines)
	msg := res.Subject + "\n\n" + strings.Join(res.Body, "\n") + "\n"
	var gc []gitx.Change
	for _, p := range changes {
		w, keep := desired[p]
		switch {
		case !keep:
			gc = append(gc, gitx.Change{Path: p, Delete: true})
		case w.download:
			gc = append(gc, gitx.Change{Path: p, Mode: w.mode, Mark: marks[p]})
		default:
			gc = append(gc, gitx.Change{Path: p, Mode: w.mode, Inline: w.inline})
		}
	}
	// Deletions first: a file may be replaced by a directory of the same name.
	sort.SliceStable(gc, func(i, j int) bool { return gc[i].Delete && !gc[j].Delete })
	if err := im.Commit(gitx.Commit{Branch: o.Branch, Parent: head, Name: name, Email: email, When: when, Message: msg, Changes: gc}); err != nil {
		return nil, err
	}
	ok = true
	if err := im.Close(false); err != nil {
		return nil, err
	}
	if res.Commit, err = repo.Head(o.Branch); err != nil {
		return nil, err
	}
	if o.Push != "" {
		if err := repo.Push(o.Push, o.Branch); err != nil {
			return res, fmt.Errorf("committed %s, but pushing failed: %w", short(res.Commit), err)
		}
	}
	return res, nil
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// desiredTree is what the commit should contain: remote files and links,
// placeholders for empty directories, and the current version of remote
// entries that can't be read.
func desiredTree(tree plan.Tree, current map[string]gitx.TreeEntry, o Options) map[string]want {
	desired := map[string]want{}
	nonEmpty := map[string]bool{}
	for p, e := range tree {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			nonEmpty[d] = true
		}
		switch e.Type {
		case plan.File:
			desired[p] = want{mode: fileMode(e.Mode), hash: e.GitHash, download: true, size: e.Size}
		case plan.Symlink:
			if e.Target == "" {
				continue
			}
			desired[p] = want{mode: "120000", hash: gitx.BlobHash([]byte(e.Target)), inline: []byte(e.Target)}
		case plan.Dir:
		default:
			if cur, ok := current[p]; ok {
				desired[p] = want{mode: cur.Mode, hash: cur.Hash}
			}
		}
	}
	if o.EmptyDirs {
		for p, e := range tree {
			if e.Type == plan.Dir && !nonEmpty[p] {
				desired[p+"/"+o.Placeholder] = want{mode: "100644", hash: gitx.BlobHash(nil), inline: []byte{}, placeholder: true}
			}
		}
	}
	return desired
}

// fileMode maps a remote mode like "0755" to git's file modes.
func fileMode(mode string) string {
	if n, err := strconv.ParseUint(mode, 8, 32); err == nil && n&0o111 != 0 {
		return "100755"
	}
	return "100644"
}

// diff compares the desired tree with the current commit. It returns the
// message lines and the changed paths (sorted).
func diff(desired map[string]want, current map[string]gitx.TreeEntry, o Options) ([]Line, []string) {
	var changes []string
	var lines []Line
	// Directories that had content before / will have content after.
	had, will := dirsOf(keys(current)), dirsOf(keysW(desired))
	for p, w := range desired {
		cur, ok := current[p]
		if ok && cur.Mode == w.mode && cur.Hash == w.hash {
			continue
		}
		changes = append(changes, p)
		action := added
		if ok {
			action = changed
		}
		switch {
		case w.placeholder:
			dir := path.Dir(p)
			if had[dir] {
				// Emptied, or the placeholder name changed.
				lines = append(lines, Line{Action: changed, Path: dir + "/", Note: "(placeholder)"})
			} else {
				lines = append(lines, Line{Action: added, Path: dir + "/"})
			}
		case path.Base(p) == o.Placeholder && w.download:
			lines = append(lines, Line{Action: action, Path: p, Note: "(FROM THE REMOTE, not a placeholder)"})
		default:
			lines = append(lines, Line{Action: action, Path: p})
		}
	}
	for p, cur := range current {
		if _, ok := desired[p]; ok {
			continue
		}
		changes = append(changes, p)
		if path.Base(p) == o.Placeholder && cur.Hash == gitx.BlobHash(nil) {
			if dir := path.Dir(p); !will[dir] {
				lines = append(lines, Line{Action: deleted, Path: dir + "/"})
			}
			continue
		}
		lines = append(lines, Line{Action: deleted, Path: p})
	}
	sort.Strings(changes)
	return lines, changes
}

func keys(m map[string]gitx.TreeEntry) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func keysW(m map[string]want) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// dirsOf returns every directory that contains one of the paths.
func dirsOf(paths []string) map[string]bool {
	out := map[string]bool{}
	for _, p := range paths {
		for d := path.Dir(p); d != "." && !out[d]; d = path.Dir(d) {
			out[d] = true
		}
	}
	return out
}

// largeBlob: bigger files are streamed into git while downloading instead of
// being buffered first (other downloads wait for the importer meanwhile).
const largeBlob = 8 << 20

// beforeFetch is a test hook, called before every download round.
var beforeFetch func()

// fetch downloads the changed files into the importer. It returns the blob
// marks and the paths whose content didn't match the manifest (changed while
// downloading, or vanished).
func fetch(ctx context.Context, s *syncer.Syncer, im *gitx.Importer, desired map[string]want, changes []string) (map[string]int, []string, error) {
	if beforeFetch != nil {
		beforeFetch()
	}
	var todo []string
	for _, p := range changes {
		if w, ok := desired[p]; ok && w.download {
			todo = append(todo, p)
		}
	}
	marks := map[string]int{}
	var retry []string
	var mu sync.Mutex
	limit := int64(s.P.Config.Transfer.BatchBytes)
	var batches [][]string
	var cur []string
	var curBytes int64
	for _, p := range todo {
		n := desired[p].size
		if len(cur) > 0 && (curBytes+n > limit || len(cur) >= 1000) {
			batches = append(batches, cur)
			cur, curBytes = nil, 0
		}
		cur = append(cur, p)
		curBytes += n
	}
	if len(cur) > 0 {
		batches = append(batches, cur)
	}

	workers := max(1, s.P.Config.Transfer.Workers)
	sem := make(chan struct{}, workers)
	errs := make([]error, len(batches))
	var wg sync.WaitGroup
	for i, b := range batches {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			seen := map[string]bool{}
			gz := s.Compressible(b[0])
			errs[i] = s.C.Get(ctx, b, gz, func(p string, size, mode int64, r io.Reader) error {
				w, ok := desired[p]
				if !ok || seen[p] {
					return fmt.Errorf("unexpected file %s in response", p)
				}
				seen[p] = true
				var src io.Reader = r
				if size <= largeBlob {
					buf, err := io.ReadAll(r)
					if err != nil {
						return err
					}
					src = bytes.NewReader(buf)
				}
				mark, id, err := im.Blob(size, src)
				if err != nil {
					return err
				}
				mu.Lock()
				defer mu.Unlock()
				if id == w.hash {
					marks[p] = mark
				} else {
					retry = append(retry, p)
				}
				return nil
			})
			mu.Lock()
			for _, p := range b {
				if !seen[p] {
					retry = append(retry, p) // vanished
				}
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, nil, err
		}
	}
	return marks, retry, nil
}

// refetch tries the files that changed while downloading once more, after
// the retry delay and with fresh manifest data. Files that still don't
// match keep their current version (new ones are left out); they are
// returned.
func refetch(ctx context.Context, s *syncer.Syncer, im *gitx.Importer, o Options, desired map[string]want, current map[string]gitx.TreeEntry, retry []string, marks map[string]int) ([]string, error) {
	select {
	case <-time.After(o.RetryDelay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	sort.Strings(retry)
	fresh := map[string]remote.Entry{}
	err := s.C.Manifest(ctx, remote.ManifestOptions{Prefixes: retry, GitHash: true, Shards: 1}, func(e remote.Entry) error {
		fresh[e.Path] = e
		return nil
	})
	if err != nil {
		return nil, err
	}
	keepCurrent := func(p string) {
		if cur, ok := current[p]; ok {
			desired[p] = want{mode: cur.Mode, hash: cur.Hash}
		} else {
			delete(desired, p)
		}
	}
	var again []string
	for _, p := range retry {
		e, ok := fresh[p]
		switch {
		case !ok:
			delete(desired, p) // gone remotely
		case e.Type == "f" && e.GitHash != "":
			desired[p] = want{mode: fileMode(e.Mode), hash: e.GitHash, download: true, size: e.Size}
			again = append(again, p)
		case e.Type == "l" && e.Target != "":
			desired[p] = want{mode: "120000", hash: gitx.BlobHash([]byte(e.Target)), inline: []byte(e.Target)}
		default:
			keepCurrent(p)
		}
	}
	if len(again) == 0 {
		return nil, nil
	}
	m2, failed, err := fetch(ctx, s, im, desired, again)
	if err != nil {
		return nil, err
	}
	for p, m := range m2 {
		marks[p] = m
	}
	for _, p := range failed {
		keepCurrent(p)
	}
	sort.Strings(failed)
	return failed, nil
}
