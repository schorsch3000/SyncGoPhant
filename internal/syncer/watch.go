package syncer

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
)

// WatchOptions configure watch mode.
type WatchOptions struct {
	Scope     plan.Scope
	Debounce  time.Duration
	Poll      time.Duration // 0 disables remote polling
	AutoPull  bool
	AutoMerge string // "true", "false" or "ask"
	Notify    bool
	Yes       bool // confirm deletes without asking
	// Ready, if set, is called once the initial sync ran and the watches are
	// in place (used by tests).
	Ready func()
}

// WatchDefaults returns the options from the config.
func (s *Syncer) WatchDefaults() WatchOptions {
	c := s.P.Config.Watch
	o := WatchOptions{Debounce: 500 * time.Millisecond, Poll: 30 * time.Second, AutoPull: true, AutoMerge: "true", Notify: true}
	if d, err := time.ParseDuration(c.Debounce); err == nil {
		o.Debounce = d
	}
	if d, err := time.ParseDuration(c.Poll); err == nil {
		o.Poll = d
	}
	if c.AutoPull != nil {
		o.AutoPull = *c.AutoPull
	}
	if c.AutoMerge != "" {
		o.AutoMerge = c.AutoMerge
	}
	if c.Notify != nil {
		o.Notify = *c.Notify
	}
	return o
}

type watcher struct {
	s        *Syncer
	o        WatchOptions
	fw       *fsnotify.Watcher
	dirs     int
	pending  map[string]bool
	notified map[string]time.Time // recent problems, not repeated within problemQuiet
	held     map[string]bool      // remote changes already reported (auto_pull off)
}

// Watch uploads local changes as they happen and polls the remote side. It
// runs until ctx is canceled.
func (s *Syncer) Watch(ctx context.Context, o WatchOptions) error {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer fw.Close()
	w := &watcher{s: s, o: o, fw: fw, pending: map[string]bool{}, notified: map[string]time.Time{}, held: map[string]bool{}}
	s.Progress = false

	starts := []string(o.Scope)
	if len(starts) == 0 {
		starts = []string{""}
	}
	for _, st := range starts {
		w.addTree(st)
	}
	w.checkLimit()
	w.logf("watching %s (%d directories), polling remote every %s; Ctrl-C to stop", s.P.Root, w.dirs, durationOrOff(o.Poll))

	// Start from a consistent state.
	w.cycle(ctx, o.Scope, true)
	if o.Ready != nil {
		o.Ready()
	}

	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	var poll <-chan time.Time
	if o.Poll > 0 {
		t := time.NewTicker(o.Poll)
		defer t.Stop()
		poll = t.C
	}
	for {
		select {
		case <-ctx.Done():
			w.logf("stopped")
			return nil
		case ev, ok := <-fw.Events:
			if !ok {
				return nil
			}
			if w.event(ev) {
				debounce.Reset(o.Debounce)
			}
		case err := <-fw.Errors:
			w.logf("watch error: %v", err)
		case <-debounce.C:
			scope := w.takePending()
			if len(scope) > 0 {
				w.cycle(ctx, scope, false)
			}
		case <-poll:
			if len(w.pending) == 0 {
				w.cycle(ctx, o.Scope, true)
			}
		}
	}
}

func durationOrOff(d time.Duration) string {
	if d <= 0 {
		return "off"
	}
	return d.String()
}

func (w *watcher) logf(format string, args ...any) {
	fmt.Fprintf(w.s.Out, "%s %s\n", paint(colDim, time.Now().Format("15:04:05")), fmt.Sprintf(format, args...))
}

func (w *watcher) rel(abs string) (string, bool) {
	r, err := filepath.Rel(w.s.P.Root, abs)
	if err != nil || r == "." || strings.HasPrefix(r, "..") {
		return "", false
	}
	rel := filepath.ToSlash(r)
	if rel == ".sgp" || strings.HasPrefix(rel, ".sgp/") {
		return "", false
	}
	return rel, true
}

// addTree watches dir and all non-ignored directories below it. With
// markFiles, every file found is queued (directory created after the
// watch started: its content was never seen).
func (w *watcher) addTree(start string) {
	w.walk(start, false)
}

func (w *watcher) walk(start string, markFiles bool) {
	filepath.WalkDir(w.s.P.Abs(start), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".sgp" {
			return fs.SkipDir
		}
		rel, _ := w.rel(p)
		if rel != "" && w.s.Ignore.Ignored(rel, d.IsDir()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if err := w.fw.Add(p); err == nil {
				w.dirs++
			}
		}
		if markFiles && rel != "" {
			w.pending[rel] = true
		}
		return nil
	})
}

// event records a filesystem event. It reports whether something relevant
// happened.
func (w *watcher) event(ev fsnotify.Event) bool {
	if ev.Op == fsnotify.Chmod {
		return false
	}
	rel, ok := w.rel(ev.Name)
	if !ok || !w.o.Scope.Contains(rel) {
		return false
	}
	st, err := os.Lstat(ev.Name)
	isDir := err == nil && st.IsDir()
	if w.s.Ignore.Ignored(rel, isDir) {
		return false
	}
	w.pending[rel] = true
	if isDir && ev.Has(fsnotify.Create) {
		w.walk(rel, true)
	}
	return true
}

func (w *watcher) takePending() plan.Scope {
	var out plan.Scope
	for p := range w.pending {
		out = append(out, p)
	}
	sort.Strings(out)
	w.pending = map[string]bool{}
	return out
}

// cycle syncs scope. full is a poll over the whole watch scope.
func (w *watcher) cycle(ctx context.Context, scope plan.Scope, full bool) {
	s := w.s
	s.Shards = 0
	if !full {
		s.Shards = 1
	}
	an, err := s.Analyze(ctx, scope)
	if err != nil {
		if ctx.Err() == nil {
			w.problem(fmt.Sprintf("remote not reachable: %v", err))
		}
		return
	}
	pl := an.Plan.Filter(func(a plan.Action) bool {
		if a.Kind == plan.Hold {
			return false
		}
		if full && !s.Ignore.Polled(a.Path, a.Dir) {
			return false
		}
		if !w.o.AutoPull && a.Kind.Direction() == plan.Down {
			key := a.Path + "\x00" + hashOf(a.Remote)
			if !w.held[key] {
				w.held[key] = true
				w.logf("%s %s (auto pull is off)", paint(colYellow, "remote change"), a.Path)
			}
			return false
		}
		return true
	})
	if len(pl.Actions) == 0 {
		return
	}
	strategy := AutoMerge
	switch w.o.AutoMerge {
	case "false", "off", "no":
		strategy = Skip
	case "ask":
		strategy = Ask
	}
	rep, err := s.Execute(ctx, pl, Options{Direction: plan.Both, Strategy: strategy, Yes: w.o.Yes})
	if err != nil {
		w.problem(err.Error())
		return
	}
	for _, e := range rep.Entries {
		if e.Kind == plan.Record || e.Kind == plan.Forget {
			continue
		}
		label := e.Kind.String()
		if e.Kind == plan.Conflict {
			label = "merged"
		}
		w.logf("%s %s", paint(kindColor(e.Kind), fmt.Sprintf("%-13s", label)), e.Path)
	}
	for _, n := range rep.Notes {
		w.logf("%s %s", paint(colBlue, "i"), n)
	}
	for _, p := range rep.Problems {
		w.problem(p)
	}
}

func hashOf(e *plan.Entry) string {
	if e == nil {
		return "-"
	}
	return e.Hash
}

// problemQuiet: the same problem is reported at most once in this period.
const problemQuiet = 10 * time.Minute

func (w *watcher) problem(msg string) {
	if t, ok := w.notified[msg]; ok && time.Since(t) < problemQuiet {
		return
	}
	w.notified[msg] = time.Now()
	w.logf("%s %s", paint(colYellow, "!"), msg)
	if !w.o.Notify {
		return
	}
	if bin, err := exec.LookPath("notify-send"); err == nil {
		exec.Command(bin, "-a", "sgp", "-u", "critical", "sgp: "+filepath.Base(w.s.P.Root), msg).Start()
	}
}

// checkLimit warns if the inotify watch limit is close.
func (w *watcher) checkLimit() {
	b, err := os.ReadFile("/proc/sys/fs/inotify/max_user_watches")
	if err != nil {
		return
	}
	limit, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err == nil && w.dirs > limit*8/10 {
		w.logf("%s %d directories watched, inotify limit is %d; raise fs.inotify.max_user_watches", paint(colYellow, "!"), w.dirs, limit)
	}
}
