package snapshot

import (
	"context"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote/remotetest"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

type env struct {
	t      *testing.T
	local  string
	remote string
	repo   string
}

func setup(t *testing.T, extra string) *env {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	srv := remotetest.Start(t)
	e := &env{t: t, local: t.TempDir(), remote: filepath.Join(srv.Root, "site"), repo: filepath.Join(t.TempDir(), "site.git")}
	os.MkdirAll(filepath.Join(e.local, ".sgp"), 0o755)
	os.MkdirAll(e.remote, 0o755)
	cfg := "remote:\n  url: " + srv.URL + "\n  root: site\n  key_id: k1\nhelper:\n  data_dir: .sgp-data-test\n  allow_http: true\n" +
		"snapshot:\n  repo: " + e.repo + "\n  author: Snap <snap@test>\n" + extra
	os.WriteFile(filepath.Join(e.local, ".sgp", "config.yaml"), []byte(cfg), 0o644)
	os.WriteFile(filepath.Join(e.local, ".sgp", "secret"), []byte(base64.StdEncoding.EncodeToString(srv.Secret)), 0o600)
	return e
}

func (e *env) write(rel, content string, mode os.FileMode) {
	p := filepath.Join(e.remote, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		e.t.Fatal(err)
	}
	os.Chmod(p, mode)
}

func (e *env) run(o func(*Options)) *Result {
	e.t.Helper()
	p, err := project.Load(e.local)
	if err != nil {
		e.t.Fatal(err)
	}
	s, err := syncer.Open(p)
	if err != nil {
		e.t.Fatal(err)
	}
	s.Out, s.Err = io.Discard, io.Discard
	opts, err := Defaults(p)
	if err != nil {
		e.t.Fatal(err)
	}
	opts.RetryDelay = 10 * time.Millisecond
	if o != nil {
		o(&opts)
	}
	res, err := Run(context.Background(), s, opts)
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

func (e *env) git(args ...string) string {
	e.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", e.repo}, args...)...).CombinedOutput()
	if err != nil {
		e.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestSnapshot(t *testing.T) {
	e := setup(t, "")
	e.write("index.php", "<?php echo 1;", 0o644)
	e.write("bin/run.sh", "#!/bin/sh\n", 0o755)
	e.write("keep/.gitkeep", "real file", 0o644)
	os.MkdirAll(filepath.Join(e.remote, "uploads", "empty"), 0o755)
	os.Symlink("index.php", filepath.Join(e.remote, "current"))

	p, _ := project.Load(e.local)
	s, _ := syncer.Open(p)
	if _, err := Run(context.Background(), s, Options{Repo: e.repo}); err == nil || !strings.Contains(err.Error(), "--init") {
		t.Fatalf("missing repo: %v", err)
	}

	res := e.run(func(o *Options) { o.Init = true })
	if !res.Changed() || res.Commit == "" {
		t.Fatalf("first snapshot: %+v", res)
	}
	if res.Subject[:14] != "remote update " || !strings.HasSuffix(res.Subject, ": 5 added") {
		t.Fatalf("subject: %q", res.Subject)
	}
	body := strings.Join(res.Body, "\n")
	for _, want := range []string{"added bin/run.sh", "added current", "added index.php", "added keep/.gitkeep (FROM THE REMOTE, not a placeholder)", "added uploads/empty/"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body misses %q:\n%s", want, body)
		}
	}
	tree := e.git("ls-tree", "-r", "main")
	for _, want := range []string{"100755 blob", "120000 blob", "uploads/empty/.gitkeep"} {
		if !strings.Contains(tree, want) {
			t.Fatalf("tree misses %q:\n%s", want, tree)
		}
	}
	if got := e.git("show", "main:index.php"); got != "<?php echo 1;" {
		t.Fatalf("content: %q", got)
	}
	if got := e.git("log", "-1", "--format=%an <%ae>", "main"); strings.TrimSpace(got) != "Snap <snap@test>" {
		t.Fatalf("author: %q", got)
	}

	if res := e.run(nil); res.Changed() {
		t.Fatalf("unchanged remote committed: %+v", res)
	}

	// Edits: a file changes, one is deleted, the empty dir gets a file, a
	// new empty dir appears, and the old placeholder goes.
	e.write("index.php", "<?php echo 2;", 0o644)
	os.Remove(filepath.Join(e.remote, "bin", "run.sh"))
	e.write("uploads/empty/a.jpg", "jpg", 0o644)
	os.MkdirAll(filepath.Join(e.remote, "cache"), 0o755)
	res = e.run(nil)
	body = strings.Join(res.Body, "\n")
	for _, want := range []string{"added   cache/", "deleted bin/run.sh", "changed index.php", "added   uploads/empty/a.jpg"} {
		if !strings.Contains(body, want) {
			t.Fatalf("second body misses %q:\n%s", want, body)
		}
	}
	tree = e.git("ls-tree", "-r", "--name-only", "main")
	if strings.Contains(tree, "uploads/empty/.gitkeep") || !strings.Contains(tree, "cache/.gitkeep") {
		t.Fatalf("placeholders:\n%s", tree)
	}
	if n := strings.Count(e.git("log", "--oneline", "main"), "\n"); n != 2 {
		t.Fatalf("%d commits", n)
	}

	// A vanishing empty dir takes its placeholder along.
	os.Remove(filepath.Join(e.remote, "cache"))
	res = e.run(nil)
	if strings.Join(res.Body, "\n") != "deleted cache/" {
		t.Fatalf("third body: %v", res.Body)
	}

	// Dry run: no download, no commit.
	e.write("new.txt", "n", 0o644)
	head := e.git("rev-parse", "main")
	res = e.run(func(o *Options) { o.DryRun = true })
	if !res.Changed() || res.Commit != "" || e.git("rev-parse", "main") != head {
		t.Fatalf("dry run wrote: %+v", res)
	}
}

func TestSnapshotRetriesChangingFiles(t *testing.T) {
	e := setup(t, "")
	e.write("a.txt", "one", 0o644)
	e.write("b.txt", "stable", 0o644)
	e.run(func(o *Options) { o.Init = true })

	// a.txt changes after the manifest, before the download: the refetch
	// gets the new version.
	e.write("a.txt", "two", 0o644)
	round := 0
	beforeFetch = func() {
		round++
		if round == 1 {
			e.write("a.txt", "three!", 0o644)
		}
	}
	defer func() { beforeFetch = nil }()
	res := e.run(nil)
	if len(res.Failed) != 0 || e.git("show", "main:a.txt") != "three!" {
		t.Fatalf("refetch: failed %v, content %q", res.Failed, e.git("show", "main:a.txt"))
	}

	// Keeps changing: the old version is kept, nothing else is lost.
	e.write("a.txt", "four", 0o644)
	e.write("c.txt", "new", 0o644)
	n := 0
	beforeFetch = func() {
		n++
		e.write("a.txt", strings.Repeat("x", n), 0o644)
	}
	res = e.run(nil)
	if len(res.Failed) != 1 || res.Failed[0] != "a.txt" {
		t.Fatalf("failed: %v", res.Failed)
	}
	if e.git("show", "main:a.txt") != "three!" || e.git("show", "main:c.txt") != "new" {
		t.Fatal("kept version or other files wrong")
	}
}

func TestSnapshotHonorsIgnoreAndEmptyDirOption(t *testing.T) {
	e := setup(t, "  empty_dirs: false\n")
	os.WriteFile(filepath.Join(e.local, ".sgpignore"), []byte("*.log\n"), 0o644)
	e.write("a.txt", "a", 0o644)
	e.write("debug.log", "noise", 0o644)
	os.MkdirAll(filepath.Join(e.remote, "empty"), 0o755)
	e.run(func(o *Options) { o.Init = true })
	if tree := e.git("ls-tree", "-r", "--name-only", "main"); strings.TrimSpace(tree) != "a.txt" {
		t.Fatalf("tree: %q", tree)
	}
}
