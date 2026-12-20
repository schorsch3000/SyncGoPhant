package syncer

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"syncgophant/internal/helper"
	"syncgophant/internal/plan"
	"syncgophant/internal/project"
	"syncgophant/internal/remote"
)

// RenderHelper renders the helper for this project with the given secret
// for the project's key id.
func RenderHelper(p *project.Project, secretB64 string) (string, error) {
	c := p.Config
	return helper.Render(helper.Options{
		Keys:      map[string]string{c.Remote.KeyID: secretB64},
		Root:      c.Helper.Root,
		DataDir:   c.Helper.DataDir,
		AllowHTTP: c.Helper.AllowHTTP,
		AllowIPs:  c.Helper.AllowIPs,
	})
}

// installHelper replaces the remote helper safely: stage the new file,
// test it over HTTP with testSecret, then commit (the helper keeps the old
// one as .bak) and test again.
func (s *Syncer) installHelper(ctx context.Context, src []byte, testSecret []byte) error {
	name, err := s.C.SelfStage(ctx, src)
	if err != nil {
		return fmt.Errorf("staging the new helper: %w", err)
	}
	staged := s.C.With(s.C.StagedURL(name), "", testSecret)
	info, err := staged.Info(ctx)
	if err == nil && info.HelperVersion != helper.Version {
		err = fmt.Errorf("staged helper reports version %s, expected %s", info.HelperVersion, helper.Version)
	}
	if err != nil {
		s.C.SelfAbort(ctx, name)
		return fmt.Errorf("staged helper failed its self-test, nothing changed: %w", err)
	}
	if err := s.C.SelfCommit(ctx, name); err != nil {
		s.C.SelfAbort(ctx, name)
		return fmt.Errorf("replacing the helper: %w", err)
	}
	if _, err := s.C.With("", "", testSecret).Info(ctx); err != nil {
		return fmt.Errorf("helper replaced but not answering (the previous version is kept as %s.bak on the server): %w",
			path.Base(s.C.URL), err)
	}
	s.server.Info = nil
	s.server.save()
	return nil
}

// UpdateHelper uploads the helper of this sgp version.
func (s *Syncer) UpdateHelper(ctx context.Context) error {
	sec, err := s.P.SecretBase64()
	if err != nil {
		return err
	}
	src, err := RenderHelper(s.P, sec)
	if err != nil {
		return err
	}
	if err := s.installHelper(ctx, []byte(src), s.C.Secret); err != nil {
		return err
	}
	return project.WriteFileAtomic(s.P.Path("sgp.php"), []byte(src), 0o600)
}

// RotateKey replaces this client's secret on the server and locally. The
// new secret is written to .sgp/secret.new first, so it isn't lost if
// anything fails halfway.
func (s *Syncer) RotateKey(ctx context.Context) error {
	keys, err := s.C.Key(ctx, "list", "", "", false)
	if err != nil {
		return err
	}
	raw := make([]byte, 32)
	rand.Read(raw)
	newB64 := base64.StdEncoding.EncodeToString(raw)
	pending := s.P.Path("secret.new")
	if err := project.WriteFileAtomic(pending, []byte(newB64+"\n"), 0o600); err != nil {
		return err
	}
	builtin := false
	for _, id := range keys.Builtin {
		builtin = builtin || id == s.P.Config.Remote.KeyID
	}
	var src string
	if builtin {
		if src, err = RenderHelper(s.P, newB64); err != nil {
			return err
		}
		if err := s.installHelper(ctx, []byte(src), raw); err != nil {
			return fmt.Errorf("%w (new secret kept in %s)", err, pending)
		}
	} else {
		if _, err := s.C.Key(ctx, "add", s.P.Config.Remote.KeyID, newB64, true); err != nil {
			return err
		}
		if _, err := s.C.With("", "", raw).Info(ctx); err != nil {
			return fmt.Errorf("new key not accepted (new secret kept in %s): %w", pending, err)
		}
	}
	if err := os.Rename(pending, s.P.Path("secret")); err != nil {
		return fmt.Errorf("key rotated, but saving it failed; the new secret is in %s: %w", pending, err)
	}
	s.C.Secret = raw
	if builtin {
		project.WriteFileAtomic(s.P.Path("sgp.php"), []byte(src), 0o600)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Journal and lock annotations

func ago(t int64) string {
	d := time.Since(time.Unix(t, 0)).Round(time.Minute)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// annotate adds who changed remote files (from the journal) and locks held
// by others to the plan's reasons. Failures are ignored: it's decoration.
func (s *Syncer) annotate(ctx context.Context, pl *plan.Plan) {
	var remoteSide []string
	needLocks := false
	for _, a := range pl.Actions {
		switch a.Kind {
		case plan.Pull, plan.DeleteLocal, plan.Conflict, plan.MkdirLocal, plan.RmdirLocal:
			remoteSide = append(remoteSide, a.Path)
		}
		if a.Kind == plan.Push || a.Kind == plan.Conflict || a.Kind == plan.DeleteRemote {
			needLocks = true
		}
	}
	if len(remoteSide) > 0 {
		if j, err := s.C.JournalLatest(ctx, remoteSide); err == nil {
			for i, a := range pl.Actions {
				e, ok := j[a.Path]
				if !ok {
					continue
				}
				if (a.Remote != nil && (e.New == a.Remote.Hash || e.New == "dir")) || (a.Remote == nil && (e.Op == "delete" || e.Op == "rmdir")) {
					pl.Actions[i].Reason += fmt.Sprintf(" (by %s, %s)", e.User, ago(e.Time))
				}
			}
		}
	}
	if needLocks {
		if err := s.loadLocks(ctx); err == nil {
			for i, a := range pl.Actions {
				if l, p, ok := s.lockedByOther(a.Path); ok {
					pl.Actions[i].Reason += fmt.Sprintf(" (locked by %s%s)", l.User, lockWhere(p, a.Path))
				}
			}
		}
	}
}

func lockWhere(lockPath, p string) string {
	if lockPath == p {
		return ""
	}
	return " via " + lockPath + "/"
}

func (s *Syncer) loadLocks(ctx context.Context) error {
	if s.locks != nil {
		return nil
	}
	locks, user, err := s.C.Locks(ctx)
	if err != nil {
		return err
	}
	s.locks, s.lockUser = locks, user
	return nil
}

// lockedByOther reports a lock by another user on p or one of its parents.
func (s *Syncer) lockedByOther(p string) (remote.Lock, string, bool) {
	for q := p; ; {
		if l, ok := s.locks[q]; ok && l.User != s.lockUser {
			return l, q, true
		}
		if q == "" {
			return remote.Lock{}, "", false
		}
		if q = path.Dir(q); q == "." {
			q = ""
		}
	}
}

// enforceLocks removes uploads and remote deletes of paths locked by
// others from list, reporting them.
func (s *Syncer) enforceLocks(ctx context.Context, list []plan.Action, rep *Report) []plan.Action {
	if s.opts.IgnoreLocks || len(list) == 0 {
		return list
	}
	if err := s.loadLocks(ctx); err != nil {
		var he *remote.Error
		if errors.As(err, &he) && he.Code == "op" {
			return list // helper without lock support
		}
		rep.problem("cannot check locks: %v", err)
		return list
	}
	out := list[:0]
	for _, a := range list {
		if l, p, ok := s.lockedByOther(a.Path); ok {
			msg := ""
			if l.Message != "" {
				msg = ": " + l.Message
			}
			rep.problem("%s %s: locked by %s%s since %s%s (use --ignore-locks to override)",
				a.Kind, a.Path, l.User, lockWhere(p, a.Path), ago(l.Time), msg)
			if a.Explicit {
				rep.unresolved(a.Path)
			}
			continue
		}
		out = append(out, a)
	}
	return out
}
