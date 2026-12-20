package syncer

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/helper"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
)

// RenderHelper renders the helper for this project with the given secret
// for the project's key id. Without helper.data_dir in the config, the one
// of the previously rendered .sgp/sgp.php is used.
func RenderHelper(p *project.Project, secretB64 string) (string, error) {
	c := p.Config
	dataDir := c.Helper.DataDir
	if dataDir == "" {
		dataDir = renderedDataDir(p)
	}
	if dataDir == "" {
		return "", fmt.Errorf("helper.data_dir is not set in %s (and no .sgp/sgp.php to take it from); "+
			"use the one the server uses (sgp info shows it), so keys, journal and locks are kept", p.ConfigPath())
	}
	return helper.Render(helper.Options{
		Keys:      map[string]string{c.Remote.KeyID: secretB64},
		Root:      c.Helper.Root,
		DataDir:   dataDir,
		AllowHTTP: c.Helper.AllowHTTP,
		AllowIPs:  c.Helper.AllowIPs,
	})
}

// VersionError reports that sgp and the helper on the server differ.
type VersionError struct {
	Helper, Sgp string
}

func (e *VersionError) Error() string {
	if CompareVersions(e.Helper, e.Sgp) < 0 {
		return fmt.Sprintf("helper %s on the server does not match sgp %s: run sgp helper update", e.Helper, e.Sgp)
	}
	return fmt.Sprintf("helper %s on the server does not match sgp %s: update sgp", e.Helper, e.Sgp)
}

// checkVersion refuses to talk to a helper of another version (all ops
// except info and self_update). A mismatch seen in the cached info is
// confirmed with a fresh one, since the helper may have been updated since.
func (s *Syncer) checkVersion(ctx context.Context) error {
	s.versionMu.Lock()
	defer s.versionMu.Unlock()
	if s.versionOK {
		return nil
	}
	info, err := s.Info(ctx)
	if err == nil && info.HelperVersion != helper.Version {
		info, err = s.FreshInfo(ctx)
	}
	if err != nil {
		return err
	}
	if info.HelperVersion != helper.Version {
		return &VersionError{Helper: info.HelperVersion, Sgp: helper.Version}
	}
	s.versionOK = true
	return nil
}

// CompareVersions compares dotted numeric versions like 0.4.0.
func CompareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// updateProtocol picks the newest self_update version both this sgp and
// the helper speak.
func updateProtocol(info *remote.Info) (int, error) {
	theirs := info.UpdateProtocols
	if len(theirs) == 0 {
		theirs = []int{1} // helpers before 0.4.0
	}
	best := 0
	for _, p := range helper.UpdateProtocols {
		if slices.Contains(theirs, p) {
			best = max(best, p)
		}
	}
	if best == 0 {
		return 0, fmt.Errorf("the helper %s on the server speaks update protocol %v, this sgp only %v: replace it with sgp helper install (FTP) or upload .sgp/sgp.php manually",
			info.HelperVersion, theirs, helper.UpdateProtocols)
	}
	return best, nil
}

// installHelper replaces the remote helper safely: stage the new file,
// test it over HTTP with testSecret, then commit (the helper keeps the old
// one as .bak) and test again. It works across helper versions: only info
// and self_update are used, in an update protocol both sides speak.
func (s *Syncer) installHelper(ctx context.Context, src []byte, testSecret []byte, downgrade bool) error {
	info, err := s.FreshInfo(ctx)
	if err != nil {
		return err
	}
	if !downgrade && CompareVersions(info.HelperVersion, helper.Version) > 0 {
		return fmt.Errorf("the helper %s on the server is newer than this sgp (%s): update sgp instead (or --downgrade)", info.HelperVersion, helper.Version)
	}
	proto, err := updateProtocol(info)
	if err != nil {
		return err
	}
	name, err := s.C.SelfStage(ctx, proto, src, downgrade)
	if err != nil {
		return fmt.Errorf("staging the new helper: %w", err)
	}
	staged := s.C.With(s.C.StagedURL(name), "", testSecret)
	sinfo, err := staged.Info(ctx)
	if err == nil && sinfo.HelperVersion != helper.Version {
		err = fmt.Errorf("staged helper reports version %s, expected %s", sinfo.HelperVersion, helper.Version)
	}
	if err != nil {
		s.C.SelfAbort(ctx, proto, name)
		return fmt.Errorf("staged helper failed its self-test, nothing changed: %w", err)
	}
	if err := s.C.SelfCommit(ctx, proto, name); err != nil {
		s.C.SelfAbort(ctx, proto, name)
		return fmt.Errorf("replacing the helper: %w", err)
	}
	if _, err := s.C.With("", "", testSecret).Info(ctx); err != nil {
		return fmt.Errorf("helper replaced but not answering (the previous version is kept as %s.bak on the server): %w",
			path.Base(s.C.URL), err)
	}
	s.server.Info = nil
	s.server.save()
	s.infoOnce = sync.Once{}
	s.versionOK = false
	return nil
}

// renderedDataDir returns SGP_DATA_DIR from .sgp/sgp.php, or "".
func renderedDataDir(p *project.Project) string {
	b, err := os.ReadFile(p.Path("sgp.php"))
	if err != nil {
		return ""
	}
	m := renderedDataDirRe.FindSubmatch(b)
	if m == nil {
		return ""
	}
	return strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(string(m[1]))
}

var renderedDataDirRe = regexp.MustCompile(`(?m)^const SGP_DATA_DIR = '((?:[^'\\]|\\.)*)';`)

// checkHelperConfig makes sure a helper rendered from this config keeps the
// server's data dir (keys, journal, locks, trash, hash cache live there).
// A missing helper.data_dir is taken from the server.
func (s *Syncer) checkHelperConfig(info *remote.Info) error {
	have := s.P.Config.Helper.DataDir
	if have == "" {
		have = renderedDataDir(s.P)
	}
	switch {
	case info.DataDir == "":
		return nil // helper before 0.5.0: can't tell
	case have == "":
		s.P.Config.Helper.DataDir = info.DataDir
		fmt.Fprintf(s.Err, "using the server's data dir %s; add `data_dir: %s` under helper: in %s\n", info.DataDir, info.DataDir, s.P.ConfigPath())
	case have != info.DataDir:
		return fmt.Errorf("the helper on the server uses data dir %q, but %s says %q; set helper.data_dir: %q "+
			"(otherwise added keys, the journal, locks and the trash would be left behind)", info.DataDir, s.P.ConfigPath(), have, info.DataDir)
	}
	return nil
}

// UpdateHelper uploads the helper of this sgp version. Replacing a newer
// helper needs downgrade.
func (s *Syncer) UpdateHelper(ctx context.Context, downgrade bool) error {
	info, err := s.FreshInfo(ctx)
	if err != nil {
		return err
	}
	if err := s.checkHelperConfig(info); err != nil {
		return err
	}
	sec, err := s.P.SecretBase64()
	if err != nil {
		return err
	}
	src, err := RenderHelper(s.P, sec)
	if err != nil {
		return err
	}
	if err := s.installHelper(ctx, []byte(src), s.C.Secret, downgrade); err != nil {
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
		info, err := s.FreshInfo(ctx)
		if err != nil {
			return err
		}
		if err := s.checkHelperConfig(info); err != nil {
			return err
		}
		if src, err = RenderHelper(s.P, newB64); err != nil {
			return err
		}
		if err := s.installHelper(ctx, []byte(src), raw, false); err != nil {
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
