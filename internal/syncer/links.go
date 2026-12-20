package syncer

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/state"
)

// Symlinks are synced as links: only the target text is compared and
// transferred, and neither side ever follows a link.

// pullLinks creates the symlinks among list locally and returns the rest.
// The target comes from the manifest, so nothing is downloaded.
func (s *Syncer) pullLinks(list []plan.Action, rep *Report) []plan.Action {
	rest := list[:0:0]
	for _, a := range list {
		if !a.IsLink() {
			rest = append(rest, a)
			continue
		}
		if err := s.pullLink(a); err != nil {
			rep.problem("pull %s: %v", a.Path, err)
			continue
		}
		rep.ok(plan.Pull, a.Path)
	}
	return rest
}

func (s *Syncer) pullLink(a plan.Action) error {
	if err := s.checkLocalParents(a.Path); err != nil {
		return err
	}
	if !s.localUnchanged(a.Path, a.Local) {
		return fmt.Errorf("changed locally meanwhile, not overwritten")
	}
	if a.Backup {
		if err := s.backupLocal(a.Path); err != nil {
			return fmt.Errorf("cannot keep local version: %w", err)
		}
	}
	dst := s.P.Abs(a.Path)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := replaceWithLink(dst, a.Remote.Target); err != nil {
		return err
	}
	st, err := os.Lstat(dst)
	if err != nil {
		return err
	}
	s.removeBase(a.Path)
	s.State.Set(a.Path, &state.File{
		Hash: a.Remote.Hash, Size: a.Remote.Size, LocalMtime: st.ModTime().UnixNano(),
		RemoteMtime: a.Remote.Mtime, RemoteMode: a.Remote.Mode,
	})
	return nil
}

// replaceWithLink atomically replaces dst (file or link) with a symlink.
func replaceWithLink(dst, target string) error {
	for i := 0; ; i++ {
		tmp := filepath.Join(filepath.Dir(dst), fmt.Sprintf(".%s.sgp-tmp-%d-%d", filepath.Base(dst), os.Getpid(), i))
		err := os.Symlink(target, tmp)
		if os.IsExist(err) && i < 10 {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.Rename(tmp, dst); err != nil {
			os.Remove(tmp)
			return err
		}
		return nil
	}
}

// pushLinks creates the symlinks among list on the server and returns the rest.
func (s *Syncer) pushLinks(ctx context.Context, list []plan.Action, rep *Report) []plan.Action {
	rest := list[:0:0]
	var items []*pending
	var files []remote.PutFile
	for _, a := range list {
		if !a.IsLink() {
			rest = append(rest, a)
			continue
		}
		st, err := os.Lstat(s.P.Abs(a.Path))
		target, lerr := os.Readlink(s.P.Abs(a.Path))
		if err != nil || lerr != nil || target != a.Local.Target {
			rep.problem("push %s: changed locally meanwhile, run again", a.Path)
			continue
		}
		items = append(items, &pending{action: a, size: a.Local.Size, hash: a.Local.Hash, mtime: st.ModTime().UnixNano()})
		files = append(files, remote.PutFile{Path: a.Path, Expect: expectFor(a), Link: target})
	}
	if len(files) == 0 {
		return rest
	}
	info, err := s.Info(ctx)
	if err == nil && !info.Features.Symlink {
		err = fmt.Errorf("the helper on the server can't create symlinks (helper %s; update it with sgp helper update, or symlink() is disabled)", info.HelperVersion)
	}
	var res []remote.Result
	if err == nil {
		res, err = s.C.Put(ctx, files, false)
	}
	if err != nil {
		for _, p := range items {
			rep.problem("push %s: %v", p.action.Path, err)
		}
		return rest
	}
	byPath := map[string]remote.Result{}
	for _, r := range res {
		byPath[r.Path] = r
	}
	for _, p := range items {
		r, ok := byPath[p.action.Path]
		if !ok {
			rep.problem("push %s: no result from server", p.action.Path)
			continue
		}
		s.pushResult(p, r, rep)
	}
	return rest
}

// checkLocalParents refuses local writes below a symlinked directory: they
// would land outside the working copy (or in another part of it).
func (s *Syncer) checkLocalParents(rel string) error {
	cur := s.P.Root
	for _, part := range strings.Split(path.Dir(rel), "/") {
		if part == "." {
			break
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if err != nil {
			return nil // missing parents are created as directories
		}
		if st.Mode()&os.ModeSymlink != 0 {
			r, _ := filepath.Rel(s.P.Root, cur)
			return fmt.Errorf("local path contains a symlink (%s), not written through it", filepath.ToSlash(r))
		}
	}
	return nil
}

// LinkText is how a symlink is shown in diffs.
func LinkText(target string) string { return "symlink -> " + target + "\n" }

// DiffFile returns a file to diff for one side of an action: the path of a
// regular file, or a temp file in dir describing a symlink.
func DiffFile(dir, name string, e *plan.Entry, abs string) string {
	switch {
	case e == nil:
		return ""
	case e.IsLink():
		f := filepath.Join(dir, name)
		os.WriteFile(f, []byte(LinkText(e.Target)), 0o600)
		return f
	}
	return abs
}

// RestoreLink makes rel a symlink to target, keeping the current version in
// the history.
func (s *Syncer) RestoreLink(rel, target string) error {
	if err := s.checkLocalParents(rel); err != nil {
		return err
	}
	if err := s.backupLocal(rel); err != nil {
		return err
	}
	abs := s.P.Abs(rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return replaceWithLink(abs, target)
}
