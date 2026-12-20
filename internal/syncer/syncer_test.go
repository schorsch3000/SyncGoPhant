package syncer_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote/remotetest"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

type env struct {
	t      *testing.T
	srv    *remotetest.Server
	local  string
	remote string // project root on the server
}

func setup(t *testing.T, extraConfig string) *env {
	t.Helper()
	srv := remotetest.Start(t)
	local := t.TempDir()
	os.MkdirAll(filepath.Join(local, ".sgp"), 0o755)
	cfg := "remote:\n  url: " + srv.URL + "\n  root: site\n  key_id: k1\nhelper:\n  data_dir: .sgp-data-test\n  allow_http: true\n" + extraConfig
	os.WriteFile(filepath.Join(local, ".sgp", "config.yaml"), []byte(cfg), 0o644)
	os.WriteFile(filepath.Join(local, ".sgp", "secret"), []byte(base64.StdEncoding.EncodeToString(srv.Secret)), 0o600)
	e := &env{t: t, srv: srv, local: local, remote: filepath.Join(srv.Root, "site")}
	os.MkdirAll(e.remote, 0o755)
	return e
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(root, rel string) string {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func exists(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil
}

func (e *env) syncer() *syncer.Syncer {
	p, err := project.Load(e.local)
	if err != nil {
		e.t.Fatal(err)
	}
	s, err := syncer.Open(p)
	if err != nil {
		e.t.Fatal(err)
	}
	s.Out, s.Err = io.Discard, io.Discard
	return s
}

func (e *env) run(dir plan.Direction, scope ...string) (*syncer.Report, *plan.Plan) {
	e.t.Helper()
	s := e.syncer()
	ctx := context.Background()
	an, err := s.Analyze(ctx, scope)
	if err != nil {
		e.t.Fatal(err)
	}
	pl := an.Plan.ForDirection(dir)
	rep, err := s.Execute(ctx, pl, syncer.Options{Yes: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return rep, pl
}

func (e *env) status() map[string]string {
	e.t.Helper()
	s := e.syncer()
	an, err := s.Analyze(context.Background(), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	m := map[string]string{}
	for _, a := range an.Plan.Actions {
		if a.Kind != plan.Record && a.Kind != plan.Forget {
			m[a.Path] = a.Kind.String()
		}
	}
	return m
}

func TestCloneAndTwoWaySync(t *testing.T) {
	e := setup(t, "")
	write(t, e.remote, "index.php", "<?php echo 'v1';")
	write(t, e.remote, "lib/a.php", "a1")
	write(t, e.remote, "lib/b.php", "b1")
	write(t, e.remote, "lib/c.php", "c1")
	write(t, e.remote, "lib/e.php", "e1")
	write(t, e.remote, "lib/f.php", "f1")
	os.MkdirAll(filepath.Join(e.remote, "uploads", "empty"), 0o755)

	rep, _ := e.run(plan.Down)
	if rep.Failed() {
		t.Fatalf("pull problems: %v", rep.Problems)
	}
	if read(e.local, "lib/a.php") != "a1" || !exists(e.local, "uploads/empty") {
		t.Fatal("pull incomplete")
	}
	if st := e.status(); len(st) != 0 {
		t.Fatalf("not in sync after pull: %v", st)
	}

	// Changes on both sides.
	write(t, e.local, "lib/a.php", "a2-local")
	write(t, e.remote, "lib/b.php", "b2-remote")
	write(t, e.local, "lib/c.php", "c2-local")
	write(t, e.remote, "lib/c.php", "c2-remote")
	write(t, e.local, "new/d.php", "d-new")
	os.Remove(filepath.Join(e.remote, "lib/e.php"))
	os.Remove(filepath.Join(e.local, "lib/f.php"))
	os.MkdirAll(filepath.Join(e.local, "newempty"), 0o755)
	os.Remove(filepath.Join(e.remote, "uploads", "empty"))

	want := map[string]string{
		"lib/a.php": "push", "lib/b.php": "pull", "lib/c.php": "CONFLICT",
		"new": "mkdir remote", "new/d.php": "push", "lib/e.php": "delete local", "lib/f.php": "delete remote",
		"newempty": "mkdir remote", "uploads/empty": "rmdir local",
	}
	st := e.status()
	for p, k := range want {
		if st[p] != k {
			t.Errorf("status %s = %q, want %q", p, st[p], k)
		}
	}
	if len(st) != len(want) {
		t.Errorf("status: %v", st)
	}

	rep, _ = e.run(plan.Both)
	if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "lib/c.php") {
		t.Fatalf("problems: %v", rep.Problems)
	}
	checks := []struct{ root, rel, want string }{
		{e.remote, "lib/a.php", "a2-local"},
		{e.local, "lib/b.php", "b2-remote"},
		{e.local, "lib/c.php", "c2-local"},
		{e.remote, "lib/c.php", "c2-remote"},
		{e.remote, "new/d.php", "d-new"},
		{e.local, "lib/e.php", "<missing>"},
		{e.remote, "lib/f.php", "<missing>"},
	}
	for _, c := range checks {
		if got := read(c.root, c.rel); got != c.want {
			t.Errorf("%s: %q, want %q", c.rel, got, c.want)
		}
	}
	if !exists(e.remote, "newempty") || exists(e.local, "uploads/empty") {
		t.Error("directory sync failed")
	}
	if st := e.status(); len(st) != 1 || st["lib/c.php"] != "CONFLICT" {
		t.Fatalf("after sync: %v", st)
	}
	// Locally deleted files go to the history.
	hist, _ := filepath.Glob(filepath.Join(e.local, ".sgp", "history", "*", "lib", "e.php"))
	if len(hist) != 1 {
		t.Error("no history copy of locally deleted file")
	}
	// Base copies exist for text files.
	if read(e.local, ".sgp/base/lib/a.php") != "a2-local" {
		t.Error("base copy missing")
	}
}

func TestPushDetectsRemoteChangeAfterScan(t *testing.T) {
	e := setup(t, "")
	write(t, e.remote, "x.php", "v1")
	e.run(plan.Down)
	write(t, e.local, "x.php", "v2-local")

	s := e.syncer()
	ctx := context.Background()
	an, err := s.Analyze(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A colleague saves between scan and upload.
	write(t, e.remote, "x.php", "v2-colleague")
	rep, err := s.Execute(ctx, an.Plan.ForDirection(plan.Up), syncer.Options{Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	if read(e.remote, "x.php") != "v2-colleague" {
		t.Fatal("remote change was overwritten")
	}
	if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "changed remotely") {
		t.Fatalf("problems: %v", rep.Problems)
	}
}

func TestIgnoreScopeAndLargeFiles(t *testing.T) {
	e := setup(t, "transfer:\n  batch_bytes: 256KB\n")
	write(t, e.local, ".sgpignore", "*.log\ncache/\n")
	write(t, e.local, "app/sub/.sgpignore", "secret.txt\n")
	write(t, e.local, "app/a.php", "a")
	write(t, e.local, "app/x.log", "log")
	write(t, e.local, "app/sub/secret.txt", "s")
	write(t, e.local, "cache/big.bin", "c")
	write(t, e.local, "other/o.php", "o")
	write(t, e.remote, "cache/remote-only.bin", "r")
	write(t, e.remote, "app/remote.log", "r")

	big := make([]byte, 700<<10)
	rand.Read(big)
	os.WriteFile(filepath.Join(e.local, "app", "big.bin"), big, 0o644)
	exact := make([]byte, 512<<10) // exact multiple of the chunk size
	rand.Read(exact)
	os.WriteFile(filepath.Join(e.local, "app", "exact.bin"), exact, 0o644)

	rep, pl := e.run(plan.Up, "app")
	if rep.Failed() {
		t.Fatalf("problems: %v", rep.Problems)
	}
	var paths []string
	for _, a := range pl.Actions {
		paths = append(paths, a.Path)
	}
	sort.Strings(paths)
	if strings.Join(paths, ",") != "app,app/a.php,app/big.bin,app/exact.bin,app/sub" {
		t.Fatalf("planned: %v", paths)
	}
	if b, _ := os.ReadFile(filepath.Join(e.remote, "app", "big.bin")); !bytes.Equal(b, big) {
		t.Fatal("large file mismatch")
	}
	if b, _ := os.ReadFile(filepath.Join(e.remote, "app", "exact.bin")); !bytes.Equal(b, exact) {
		t.Fatal("exact-size file mismatch")
	}
	for _, p := range []string{"app/x.log", "app/sub/secret.txt", "other/o.php", "app/sub/.sgpignore", ".sgpignore"} {
		if exists(e.remote, p) {
			t.Errorf("%s must not be uploaded", p)
		}
	}
	// Remote-only ignored files are not pulled.
	e.run(plan.Down)
	if exists(e.local, "cache/remote-only.bin") || exists(e.local, "app/remote.log") {
		t.Error("ignored remote files pulled")
	}
}

func removeFile(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
}

func globOne(t *testing.T, root, pattern string) string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
	if len(m) != 1 {
		t.Fatalf("glob %s: %v", pattern, m)
	}
	b, _ := os.ReadFile(m[0])
	return string(b)
}
