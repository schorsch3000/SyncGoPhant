package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/schorsch3000/SyncGoPhant/internal/merge"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/scan"
	"github.com/schorsch3000/SyncGoPhant/internal/state"
)

// Strategy decides how conflicts are handled.
type Strategy int

const (
	Ask       Strategy = iota // prompt if interactive, else skip
	Skip                      // leave conflicts alone
	Mine                      // local version wins
	Theirs                    // remote version wins
	Merge                     // 3-way merge, unclean results are written with markers
	AutoMerge                 // 3-way merge only if clean (and lint passes), else leave the conflict
)

var errNotClean = errors.New("changed on both sides; automatic merge not possible (conflicting lines), not uploaded")

// conflictCase classifies a conflict.
type conflictCase int

const (
	caseBoth       conflictCase = iota // exists on both sides, different
	caseLocalOnly                      // modified locally, deleted remotely
	caseRemoteOnly                     // deleted locally, modified remotely
	caseManual                         // file vs directory etc.
)

func classify(a plan.Action) conflictCase {
	isFile := func(e *plan.Entry) bool { return e == nil || e.Type == plan.File || e.Type == plan.Symlink }
	switch {
	case a.Dir || !isFile(a.Local) || !isFile(a.Remote):
		return caseManual
	case a.Local != nil && a.Remote != nil:
		return caseBoth
	case a.Local != nil:
		return caseLocalOnly
	case a.Remote != nil:
		return caseRemoteOnly
	}
	return caseManual
}

// mergeable reports whether a both-sides conflict can be merged: not if
// either side is a symlink.
func mergeable(a plan.Action, c conflictCase) bool {
	return c == caseBoth && !a.Local.IsLink() && !a.Remote.IsLink()
}

var errLinkMerge = errors.New("symlink, can't merge: choose mine or theirs")

func up(opts Options) bool   { return opts.Direction == plan.Both || opts.Direction == plan.Up }
func down(opts Options) bool { return opts.Direction == plan.Both || opts.Direction == plan.Down }

// resolveConflicts handles every conflict according to opts and returns the
// actions that implement the decisions.
func (s *Syncer) resolveConflicts(ctx context.Context, list []plan.Action, opts Options, rep *Report) []plan.Action {
	var out []plan.Action
	sticky := Ask
	quit := false
	for _, a := range list {
		c := classify(a)
		if c == caseManual {
			rep.problem("CONFLICT %s: %s (resolve manually)", a.Path, a.Reason)
			continue
		}
		strategy := opts.Strategy
		if sticky != Ask {
			strategy = sticky
		}
		if quit {
			strategy = Skip
		}
		if strategy == Ask && !s.TTY {
			strategy = Skip
		}
		for {
			if strategy == Ask {
				var all bool
				strategy, all = s.askConflict(ctx, a, c, opts)
				if all {
					sticky = strategy
				}
				if strategy == -1 {
					quit, strategy = true, Skip
				}
			}
			acts, retry, err := s.applyStrategy(ctx, a, c, strategy, opts, rep)
			if err != nil {
				rep.problem("CONFLICT %s: %v", a.Path, err)
				if opts.Strategy == Ask && s.TTY && sticky == Ask {
					fmt.Fprintln(s.Err, paint(colYellow, "! ")+err.Error())
					strategy = Ask
					rep.dropLast()
					continue
				}
			}
			if retry {
				strategy = Ask
				continue
			}
			if err == nil && strategy != Skip {
				rep.ok(plan.Conflict, a.Path)
			}
			out = append(out, acts...)
			break
		}
	}
	return out
}

func (r *Report) dropLast() {
	r.mu.Lock()
	if len(r.Problems) > 0 {
		r.Problems = r.Problems[:len(r.Problems)-1]
	}
	r.mu.Unlock()
}

// askConflict prompts for one conflict. It returns the strategy, whether it
// applies to all remaining conflicts, and -1 for quit.
func (s *Syncer) askConflict(ctx context.Context, a plan.Action, c conflictCase, opts Options) (Strategy, bool) {
	var opt []string
	mine := "[m]ine"
	if !up(opts) {
		mine = "[m]ine (keep, upload with next push)"
	}
	opt = append(opt, mine)
	if down(opts) {
		opt = append(opt, "[t]heirs")
	}
	if mergeable(a, c) {
		opt = append(opt, "[3]-way merge")
		if merge.Command(s.P.Config.Merge.Tool) != "" {
			opt = append(opt, "[e]xternal tool")
		}
	}
	opt = append(opt, "[d]iff", "[s]kip", "[M]ine for all")
	if down(opts) {
		opt = append(opt, "[T]heirs for all")
	}
	opt = append(opt, "[q]uit")
	in := s.reader()
	for {
		fmt.Fprintf(s.Err, "%s %s %s\n  %s: ", paint(colBold+colRed, "CONFLICT"), a.Path,
			paint(colDim, "("+a.Reason+")"), strings.Join(opt, " "))
		line, err := in.ReadString('\n')
		if err != nil {
			return -1, false
		}
		switch strings.TrimSpace(line) {
		case "m":
			return Mine, false
		case "M":
			return Mine, true
		case "t":
			if down(opts) {
				return Theirs, false
			}
		case "T":
			if down(opts) {
				return Theirs, true
			}
		case "3":
			if mergeable(a, c) {
				return Merge, false
			}
		case "e":
			if mergeable(a, c) && merge.Command(s.P.Config.Merge.Tool) != "" {
				return strategyTool, false
			}
		case "d":
			s.showConflictDiff(ctx, a)
		case "s", "":
			return Skip, false
		case "q":
			return -1, false
		}
	}
}

// strategyTool runs the external merge tool directly.
const strategyTool Strategy = 100

// applyStrategy turns a decision into actions. retry asks to prompt again.
func (s *Syncer) applyStrategy(ctx context.Context, a plan.Action, c conflictCase, st Strategy, opts Options, rep *Report) (acts []plan.Action, retry bool, err error) {
	switch st {
	case Skip:
		rep.problem("CONFLICT %s: %s (not resolved)", a.Path, a.Reason)
		return nil, false, nil
	case Mine:
		if !up(opts) {
			return nil, false, s.keepMine(ctx, a, c, rep)
		}
		switch c {
		case caseBoth:
			return []plan.Action{{Kind: plan.Push, Path: a.Path, Reason: "mine", Local: a.Local, Remote: a.Remote, Explicit: true}}, false, nil
		case caseLocalOnly:
			return []plan.Action{{Kind: plan.Push, Path: a.Path, Reason: "mine", Local: a.Local, Explicit: true}}, false, nil
		case caseRemoteOnly:
			return []plan.Action{{Kind: plan.DeleteRemote, Path: a.Path, Reason: "mine", Remote: a.Remote, Explicit: true}}, false, nil
		}
	case Theirs:
		if !down(opts) {
			return nil, false, errors.New("theirs is not available for push; use pull or sync")
		}
		switch c {
		case caseBoth:
			return []plan.Action{{Kind: plan.Pull, Path: a.Path, Reason: "theirs", Local: a.Local, Remote: a.Remote, Backup: true, Explicit: true}}, false, nil
		case caseLocalOnly:
			return []plan.Action{{Kind: plan.DeleteLocal, Path: a.Path, Reason: "theirs", Local: a.Local, Explicit: true}}, false, nil
		case caseRemoteOnly:
			return []plan.Action{{Kind: plan.Pull, Path: a.Path, Reason: "theirs", Remote: a.Remote, Explicit: true}}, false, nil
		}
	case Merge, strategyTool:
		if c != caseBoth {
			return nil, false, errors.New("merge needs the file on both sides")
		}
		if !mergeable(a, c) {
			return nil, false, errLinkMerge
		}
		return s.mergeConflict(ctx, a, st == strategyTool, false, opts, rep)
	case AutoMerge:
		if !mergeable(a, c) {
			return nil, false, errors.New(a.Reason + "; needs manual resolution (sgp resolve)")
		}
		return s.mergeConflict(ctx, a, false, true, opts, rep)
	}
	return nil, false, fmt.Errorf("unsupported choice")
}

// fetchRemote downloads the remote version of a conflict and verifies it is
// still the one the plan saw.
func (s *Syncer) fetchRemote(ctx context.Context, a plan.Action) ([]byte, error) {
	var data []byte
	found := false
	err := s.C.Get(ctx, []string{a.Path}, s.compressible(a.Path), func(p string, size, mode int64, r io.Reader) error {
		b, err := io.ReadAll(r)
		data, found = b, true
		return err
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("vanished remotely")
	}
	if scan.HashBytes(data) != a.Remote.Hash {
		return nil, errors.New("changed remotely again, run again")
	}
	return data, nil
}

// readLocal reads the local version and verifies it is the one the plan saw.
func (s *Syncer) readLocal(a plan.Action) ([]byte, error) {
	data, err := os.ReadFile(s.P.Abs(a.Path))
	if err != nil {
		return nil, err
	}
	if scan.HashBytes(data) != a.Local.Hash {
		return nil, errors.New("changed locally meanwhile, run again")
	}
	return data, nil
}

// readBase returns the stored base content, or nil if there is none.
func (s *Syncer) readBase(a plan.Action) []byte {
	if a.Base == nil || !a.Base.BaseStored {
		return nil
	}
	b, err := os.ReadFile(s.basePath(a.Path))
	if err != nil || scan.HashBytes(b) != a.Base.Hash {
		return nil
	}
	return b
}

// rebaseToRemote records the remote version as the last synced one, so the
// local version shows up as a local change.
func (s *Syncer) rebaseToRemote(a plan.Action, remoteData []byte) {
	stored := false
	if remoteData != nil {
		stored = s.storeBase(a.Path, remoteData)
	} else {
		s.removeBase(a.Path)
	}
	s.State.Set(a.Path, &state.File{
		Hash: a.Remote.Hash, Size: a.Remote.Size, RemoteMtime: a.Remote.Mtime, RemoteMode: a.Remote.Mode,
		BaseStored: stored,
	})
}

// keepMine resolves in favor of the local version without uploading (pull).
func (s *Syncer) keepMine(ctx context.Context, a plan.Action, c conflictCase, rep *Report) error {
	switch c {
	case caseLocalOnly:
		s.State.Delete(a.Path)
		s.removeBase(a.Path)
	default:
		var data []byte
		if a.Remote.Size <= maxBaseSize && !a.Remote.IsLink() {
			data, _ = s.fetchRemote(ctx, a)
		}
		s.rebaseToRemote(a, data)
	}
	rep.note("kept local %s; it will be uploaded with the next push", a.Path)
	return nil
}

// mergeConflict merges local and remote. A clean result is written locally
// and pushed if the direction allows; a result with conflicts is written
// with markers for manual editing.
// With cleanOnly, nothing is written unless the merge is clean and passes
// the local PHP syntax check (if available).
func (s *Syncer) mergeConflict(ctx context.Context, a plan.Action, toolOnly, cleanOnly bool, opts Options, rep *Report) ([]plan.Action, bool, error) {
	local, err := s.readLocal(a)
	if err != nil {
		return nil, false, err
	}
	remoteData, err := s.fetchRemote(ctx, a)
	if err != nil {
		return nil, false, err
	}
	if !scan.IsText(local) || !scan.IsText(remoteData) {
		return nil, false, errors.New("binary file, can't merge: choose mine or theirs")
	}
	base := s.readBase(a)
	merged, conflicts, err := merge.Three(local, base, remoteData)
	if err != nil {
		return nil, false, err
	}
	if cleanOnly {
		if conflicts {
			return nil, false, errNotClean
		}
		if s.needsLint(a.Path) && s.lintMode(ctx, rep) != "off" {
			if _, err := exec.LookPath("php"); err == nil {
				if msg := lintLocal(merged); msg != "" {
					return nil, false, errors.New("automatic merge result fails the syntax check, not applied: " + msg)
				}
			}
		}
	}
	tool := merge.Command(s.P.Config.Merge.Tool)
	if tool != "" && !cleanOnly && (toolOnly || conflicts) && s.TTY {
		fmt.Fprintf(s.Err, "starting merge tool for %s ...\n", a.Path)
		out, err := merge.RunTool(tool, a.Path, local, base, remoteData, merged)
		if err != nil {
			return nil, false, err
		}
		merged, conflicts = out, merge.HasMarkers(out)
	}

	if err := s.backupLocal(a.Path); err != nil {
		return nil, false, fmt.Errorf("cannot keep local version: %w", err)
	}
	if err := s.writeLocal(a.Path, merged); err != nil {
		return nil, false, err
	}
	s.rebaseToRemote(a, remoteData)
	if conflicts {
		rep.problem("CONFLICT %s: merged with conflict markers; edit the file, then push", a.Path)
		return nil, false, nil
	}
	if bytes.Equal(merged, remoteData) {
		return nil, false, nil
	}
	if !up(opts) {
		rep.note("merged %s; it will be uploaded with the next push", a.Path)
		return nil, false, nil
	}
	st, err := os.Stat(s.P.Abs(a.Path))
	if err != nil {
		return nil, false, err
	}
	le := &plan.Entry{Type: plan.File, Size: st.Size(), Mtime: st.ModTime().UnixNano(), Hash: scan.HashBytes(merged)}
	return []plan.Action{{Kind: plan.Push, Path: a.Path, Reason: "merged", Local: le, Remote: a.Remote, Explicit: true}}, false, nil
}

// writeLocal replaces a local file atomically, keeping its mode.
func (s *Syncer) writeLocal(rel string, data []byte) error {
	abs := s.P.Abs(rel)
	if err := s.checkLocalParents(rel); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Lstat(abs); err == nil && st.Mode().IsRegular() {
		mode = st.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return project.WriteFileAtomic(abs, data, mode)
}

// showConflictDiff prints remote vs local for a conflict.
func (s *Syncer) showConflictDiff(ctx context.Context, a plan.Action) {
	tmp, err := os.MkdirTemp(s.P.Dir, "diff-")
	if err != nil {
		return
	}
	defer os.RemoveAll(tmp)
	rf, lf := DiffFile(tmp, "remote", a.Remote, ""), DiffFile(tmp, "local", a.Local, s.P.Abs(a.Path))
	if a.Remote != nil && !a.Remote.IsLink() {
		data, err := s.fetchRemote(ctx, a)
		if err != nil {
			fmt.Fprintln(s.Err, "! "+err.Error())
			return
		}
		rf = filepath.Join(tmp, "remote")
		os.WriteFile(rf, data, 0o600)
	}
	Diff(s.Err, rf, lf, "remote/"+a.Path, "local/"+a.Path)
}

// RestoreLocal writes data to rel, keeping the current version in the history.
func (s *Syncer) RestoreLocal(rel string, data []byte) error {
	if err := s.backupLocal(rel); err != nil {
		return err
	}
	return s.writeLocal(rel, data)
}
