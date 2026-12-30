package syncer

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/scan"
	"github.com/schorsch3000/SyncGoPhant/internal/state"
)

// Options control execution.
type Options struct {
	DryRun       bool
	Yes          bool           // confirm all deletes
	Direction    plan.Direction // which side may be written: Up, Down or Both
	Strategy     Strategy       // conflict handling
	ForceMarkers bool           // push files containing conflict markers
	NoLint       bool           // skip the PHP syntax check
	IgnoreLocks  bool           // upload even if others hold a lock
}

// Report collects the outcome of an execution.
type Report struct {
	mu       sync.Mutex
	Done     map[plan.Kind]int
	Problems []string
	Notes    []string
	Entries  []Entry
}

func newReport() *Report { return &Report{Done: map[plan.Kind]int{}} }

// Entry is one completed step.
type Entry struct {
	Kind plan.Kind
	Path string
}

func (r *Report) ok(k plan.Kind, path string) {
	r.mu.Lock()
	r.Done[k]++
	r.Entries = append(r.Entries, Entry{k, path})
	r.mu.Unlock()
}

func (r *Report) problem(format string, args ...any) {
	r.mu.Lock()
	r.Problems = append(r.Problems, fmt.Sprintf(format, args...))
	r.mu.Unlock()
}

// unresolved takes back a conflict counted as resolved whose resulting
// action could not run.
func (r *Report) unresolved(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, e := range r.Entries {
		if e.Kind == plan.Conflict && e.Path == path {
			r.Entries = append(r.Entries[:i], r.Entries[i+1:]...)
			r.Done[plan.Conflict]--
			return
		}
	}
}

func (r *Report) note(format string, args ...any) {
	r.mu.Lock()
	r.Notes = append(r.Notes, fmt.Sprintf(format, args...))
	r.mu.Unlock()
}

// Failed reports whether anything went wrong or was left unresolved.
func (r *Report) Failed() bool { return len(r.Problems) > 0 }

// Execute runs the plan.
func (s *Syncer) Execute(ctx context.Context, pl *plan.Plan, opts Options) (*Report, error) {
	rep := newReport()
	if opts.DryRun {
		PrintPlan(s.Out, pl, s.Verbose)
		return rep, nil
	}
	s.opts = opts
	s.histDir = ""
	s.pruneHistory()
	byKind := map[plan.Kind][]plan.Action{}
	for _, a := range pl.Actions {
		byKind[a.Kind] = append(byKind[a.Kind], a)
	}
	defer s.State.Save()

	// Ask first, so the user isn't interrupted mid-transfer: conflicts, then deletes.
	resolved := s.resolveConflicts(ctx, byKind[plan.Conflict], opts, rep)
	var deletes []plan.Action
	for _, k := range []plan.Kind{plan.DeleteLocal, plan.DeleteRemote, plan.RmdirLocal, plan.RmdirRemote} {
		deletes = append(deletes, byKind[k]...)
	}
	approved := s.confirmDeletes(deletes, opts.Yes, rep)
	for _, a := range resolved {
		if a.Kind.IsDelete() {
			approved[a.Kind] = append(approved[a.Kind], a)
		} else {
			byKind[a.Kind] = append(byKind[a.Kind], a)
		}
	}

	for _, a := range byKind[plan.Record] {
		s.record(a)
		rep.ok(plan.Record, a.Path)
	}
	for _, a := range byKind[plan.Forget] {
		s.State.Delete(a.Path)
		s.removeBase(a.Path)
		rep.ok(plan.Forget, a.Path)
	}

	byKind[plan.Push] = s.enforceLocks(ctx, byKind[plan.Push], rep)
	approved[plan.DeleteRemote] = s.enforceLocks(ctx, approved[plan.DeleteRemote], rep)

	s.mkdirLocal(byKind[plan.MkdirLocal], rep)
	s.mkdirRemote(ctx, byKind[plan.MkdirRemote], rep)
	s.State.Save()

	if err := s.pull(ctx, byKind[plan.Pull], rep); err != nil {
		return rep, err
	}
	s.State.Save()
	if err := s.push(ctx, byKind[plan.Push], rep); err != nil {
		return rep, err
	}
	s.State.Save()

	s.deleteLocal(approved[plan.DeleteLocal], rep)
	s.deleteRemote(ctx, approved[plan.DeleteRemote], rep)
	s.rmdirLocal(approved[plan.RmdirLocal], rep)
	s.rmdirRemote(ctx, approved[plan.RmdirRemote], rep)

	for _, a := range byKind[plan.Skip] {
		rep.problem("skipped %s: %s", a.Path, a.Reason)
	}
	s.State.LastSync = time.Now().UTC()
	return rep, nil
}

// confirmDeletes asks per delete: [y]es [n]o [a]ll [q]uit.
func (s *Syncer) confirmDeletes(list []plan.Action, yes bool, rep *Report) map[plan.Kind][]plan.Action {
	out := map[plan.Kind][]plan.Action{}
	if len(list) == 0 {
		return out
	}
	if !yes && !s.TTY {
		for _, a := range list {
			rep.problem("not deleted (needs confirmation, use --yes): %s %s", a.Kind, a.Path)
		}
		return out
	}
	all, quit := yes, false
	in := s.reader()
	for _, a := range list {
		if quit {
			rep.problem("not deleted: %s %s", a.Kind, a.Path)
			continue
		}
		if !all {
		ask:
			fmt.Fprintf(s.Err, "%s %s? [y]es [n]o [a]ll [q]uit: ", paint(colRed, a.Kind.String()), displayPath(a))
			line, err := in.ReadString('\n')
			if err != nil {
				line = "q"
			}
			switch strings.ToLower(strings.TrimSpace(line)) {
			case "y", "yes":
			case "n", "no":
				rep.problem("not deleted: %s %s", a.Kind, a.Path)
				continue
			case "a", "all":
				all = true
			case "q", "quit":
				quit = true
				rep.problem("not deleted: %s %s", a.Kind, a.Path)
				continue
			default:
				goto ask
			}
		}
		out[a.Kind] = append(out[a.Kind], a)
	}
	return out
}

func (s *Syncer) record(a plan.Action) {
	if a.Dir {
		s.State.Set(a.Path, &state.File{Type: "dir", RemoteMode: a.Remote.Mode})
		return
	}
	stored := false
	if a.Local.IsLink() {
		s.removeBase(a.Path)
	} else {
		stored = s.storeBaseFromFile(a.Path)
	}
	s.State.Set(a.Path, &state.File{
		Hash: a.Local.Hash, Size: a.Local.Size, LocalMtime: a.Local.Mtime,
		RemoteMtime: a.Remote.Mtime, RemoteMode: a.Remote.Mode,
		BaseStored: stored,
	})
}

func (s *Syncer) mkdirLocal(list []plan.Action, rep *Report) {
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	for _, a := range list {
		if err := s.checkLocalParents(a.Path); err != nil {
			rep.problem("mkdir local %s: %v", a.Path, err)
			continue
		}
		if err := os.MkdirAll(s.P.Abs(a.Path), 0o755); err != nil {
			rep.problem("mkdir local %s: %v", a.Path, err)
			continue
		}
		s.State.Set(a.Path, &state.File{Type: "dir", RemoteMode: a.Remote.Mode})
		rep.ok(a.Kind, a.Path)
	}
}

func (s *Syncer) mkdirRemote(ctx context.Context, list []plan.Action, rep *Report) {
	if len(list) == 0 {
		return
	}
	paths := make([]string, len(list))
	for i, a := range list {
		paths[i] = a.Path
	}
	sort.Strings(paths)
	res, err := s.C.Mkdir(ctx, paths)
	if err != nil {
		rep.problem("mkdir remote: %v", err)
		return
	}
	for _, r := range res {
		if r.Status == "ok" || r.Status == "exists" {
			s.State.Set(r.Path, &state.File{Type: "dir", RemoteMode: r.Mode})
			rep.ok(plan.MkdirRemote, r.Path)
		} else {
			rep.problem("mkdir remote %s: %s %s", r.Path, r.Status, r.Error)
		}
	}
}

// localUnchanged verifies that a local file still has the hash seen during
// the scan (or still doesn't exist if want is nil).
func (s *Syncer) localUnchanged(rel string, want *plan.Entry) bool {
	st, err := os.Lstat(s.P.Abs(rel))
	if want == nil {
		return os.IsNotExist(err)
	}
	if err == nil && want.IsLink() {
		target, err := os.Readlink(s.P.Abs(rel))
		return err == nil && target == want.Target
	}
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	if st.Size() == want.Size && st.ModTime().UnixNano() == want.Mtime && !state.Racy(want.Mtime) {
		return true
	}
	h, err := scan.HashFile(s.P.Abs(rel))
	return err == nil && h == want.Hash
}

// historyDir is the history directory of the current run.
func (s *Syncer) historyDir() string {
	if s.histDir == "" {
		s.histDir = s.P.Path("history", time.Now().Format(historyLayout))
	}
	return s.histDir
}

const historyLayout = "20060102-150405"

// backupLocal copies a local file into the history of this run.
func (s *Syncer) backupLocal(rel string) error {
	dst := filepath.Join(s.historyDir(), filepath.FromSlash(rel))
	if target, err := os.Readlink(s.P.Abs(rel)); err == nil {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		os.Remove(dst)
		return os.Symlink(target, dst)
	}
	src, err := os.ReadFile(s.P.Abs(rel))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, src, 0o644)
}

// pruneHistory removes history runs older than history.max_age.
func (s *Syncer) pruneHistory() {
	maxAge := 30 * 24 * time.Hour
	if v := s.P.Config.History.MaxAge; v != "" {
		if d, err := parseAge(v); err == nil {
			maxAge = d
		}
	}
	entries, _ := os.ReadDir(s.P.Path("history"))
	for _, e := range entries {
		t, err := time.ParseInLocation(historyLayout, e.Name(), time.Local)
		if err == nil && time.Since(t) > maxAge {
			os.RemoveAll(s.P.Path("history", e.Name()))
		}
	}
}

// parseAge accepts Go durations and days, e.g. "30d".
func parseAge(v string) (time.Duration, error) {
	if strings.HasSuffix(v, "d") {
		var n int
		if _, err := fmt.Sscanf(v, "%dd", &n); err != nil {
			return 0, err
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(v)
}

func (s *Syncer) deleteLocal(list []plan.Action, rep *Report) {
	hist := s.historyDir()
	for _, a := range list {
		if !s.localUnchanged(a.Path, a.Local) {
			rep.problem("not deleted locally, changed meanwhile: %s", a.Path)
			continue
		}
		dst := filepath.Join(hist, filepath.FromSlash(a.Path))
		os.MkdirAll(filepath.Dir(dst), 0o755)
		if err := os.Rename(s.P.Abs(a.Path), dst); err != nil {
			rep.problem("delete local %s: %v", a.Path, err)
			continue
		}
		s.State.Delete(a.Path)
		s.removeBase(a.Path)
		rep.ok(a.Kind, a.Path)
	}
}

func (s *Syncer) deleteRemote(ctx context.Context, list []plan.Action, rep *Report) {
	if len(list) == 0 {
		return
	}
	items := make([]remote.DeleteItem, len(list))
	for i, a := range list {
		items[i] = remote.DeleteItem{Path: a.Path, Expect: a.Remote.Hash}
	}
	res, err := s.C.Delete(ctx, items)
	if err != nil {
		rep.problem("delete remote: %v", err)
		return
	}
	for _, r := range res {
		switch r.Status {
		case "ok", "missing":
			s.State.Delete(r.Path)
			s.removeBase(r.Path)
			rep.ok(plan.DeleteRemote, r.Path)
		case "conflict":
			rep.problem("not deleted remotely, changed meanwhile: %s", r.Path)
		default:
			rep.problem("delete remote %s: %s %s", r.Path, r.Status, r.Error)
		}
	}
}

func byDepthDesc(list []plan.Action) {
	sort.Slice(list, func(i, j int) bool {
		di, dj := strings.Count(list[i].Path, "/"), strings.Count(list[j].Path, "/")
		return di > dj || (di == dj && list[i].Path < list[j].Path)
	})
}

func (s *Syncer) rmdirLocal(list []plan.Action, rep *Report) {
	byDepthDesc(list)
	for _, a := range list {
		if err := os.Remove(s.P.Abs(a.Path)); err != nil && !os.IsNotExist(err) {
			rep.problem("rmdir local %s: %v", a.Path, err)
			continue
		}
		s.State.Delete(a.Path)
		rep.ok(a.Kind, a.Path)
	}
}

func (s *Syncer) rmdirRemote(ctx context.Context, list []plan.Action, rep *Report) {
	if len(list) == 0 {
		return
	}
	byDepthDesc(list)
	items := make([]remote.DeleteItem, len(list))
	for i, a := range list {
		items[i] = remote.DeleteItem{Path: a.Path, Dir: true}
	}
	res, err := s.C.Delete(ctx, items)
	if err != nil {
		rep.problem("rmdir remote: %v", err)
		return
	}
	for _, r := range res {
		switch r.Status {
		case "ok", "missing":
			s.State.Delete(r.Path)
			rep.ok(plan.RmdirRemote, r.Path)
		default:
			rep.problem("rmdir remote %s: %s %s", r.Path, r.Status, r.Error)
		}
	}
}

// PrintReport writes the execution summary.
func PrintReport(s *Syncer, rep *Report) {
	var parts []string
	for _, k := range []plan.Kind{plan.Push, plan.Pull, plan.DeleteRemote, plan.DeleteLocal, plan.MkdirRemote, plan.MkdirLocal, plan.RmdirRemote, plan.RmdirLocal} {
		if n := rep.Done[k]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, k))
		}
	}
	if n := rep.Done[plan.Conflict]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d resolved", n))
	}
	if !s.Quiet {
		printEntries(s.Out, rep.Entries)
	}
	for _, n := range rep.Notes {
		fmt.Fprintln(s.Err, paint(colBlue, "i ")+n)
	}
	for _, p := range rep.Problems {
		fmt.Fprintln(s.Err, paint(colYellow, "! ")+p)
	}
	if len(parts) == 0 && len(rep.Problems) == 0 {
		fmt.Fprintln(s.Out, paint(colGreen, "in sync"))
		return
	}
	if len(parts) > 0 {
		fmt.Fprintln(s.Out, "done: "+strings.Join(parts, ", "))
	}
}

// printEntries lists the paths that were handled, by path.
func printEntries(w io.Writer, entries []Entry) {
	list := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if e.Kind != plan.Record && e.Kind != plan.Forget {
			list = append(list, e)
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	for _, e := range list {
		label, name := e.Kind.String(), e.Path
		switch e.Kind {
		case plan.Conflict:
			label = "resolved"
		case plan.MkdirLocal, plan.MkdirRemote, plan.RmdirLocal, plan.RmdirRemote:
			name += "/"
		}
		fmt.Fprintf(w, "%s %s\n", paint(kindColor(e.Kind), fmt.Sprintf("%-13s", label)), name)
	}
}
