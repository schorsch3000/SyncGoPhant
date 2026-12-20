package syncer_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

func link(t *testing.T, root, rel, target string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.Remove(p)
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

func readlink(root, rel string) string {
	t, err := os.Readlink(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "<no link>"
	}
	return t
}

func TestSymlinkSync(t *testing.T) {
	e := setup(t, "")
	write(t, e.remote, "releases/v1/index.php", "v1")
	link(t, e.remote, "current", "releases/v1")
	link(t, e.remote, "outside", "/etc")
	link(t, e.remote, "dangling", "does/not/exist")

	// Pull: links arrive as links, nothing behind them is followed.
	if rep, _ := e.run(plan.Down); rep.Failed() {
		t.Fatalf("pull: %v", rep.Problems)
	}
	if readlink(e.local, "current") != "releases/v1" || readlink(e.local, "outside") != "/etc" || readlink(e.local, "dangling") != "does/not/exist" {
		t.Fatalf("links: %q %q %q", readlink(e.local, "current"), readlink(e.local, "outside"), readlink(e.local, "dangling"))
	}
	if st := e.status(); len(st) != 0 {
		t.Fatalf("not in sync after pull: %v", st)
	}

	// Push: a new link and a retargeted one.
	write(t, e.local, "releases/v2/index.php", "v2")
	link(t, e.local, "current", "releases/v2")
	link(t, e.local, "docs", "releases/v2/index.php")
	if rep, _ := e.run(plan.Up); rep.Failed() {
		t.Fatalf("push: %v", rep.Problems)
	}
	if readlink(e.remote, "current") != "releases/v2" || readlink(e.remote, "docs") != "releases/v2/index.php" {
		t.Fatalf("remote links: %q %q", readlink(e.remote, "current"), readlink(e.remote, "docs"))
	}
	if read(e.remote, "releases/v1/index.php") != "v1" {
		t.Fatal("link target was written through")
	}

	// Remote retarget is pulled.
	link(t, e.remote, "current", "releases/v1")
	if st := e.status(); st["current"] != "pull" {
		t.Fatalf("status: %v", st)
	}
	e.run(plan.Down)
	if readlink(e.local, "current") != "releases/v1" {
		t.Fatal("retarget not pulled")
	}

	// File replaced by a link and the other way around.
	write(t, e.local, "f", "plain")
	e.run(plan.Up)
	link(t, e.local, "f", "releases")
	os.Remove(filepath.Join(e.remote, "docs"))
	write(t, e.remote, "docs", "now a file")
	if rep, _ := e.run(plan.Both); rep.Failed() {
		t.Fatalf("type change: %v", rep.Problems)
	}
	if readlink(e.remote, "f") != "releases" || read(e.local, "docs") != "now a file" || readlink(e.local, "docs") != "<no link>" {
		t.Fatalf("type change: remote f %q, local docs %q", readlink(e.remote, "f"), read(e.local, "docs"))
	}

	// Deletes on both sides.
	os.Remove(filepath.Join(e.local, "dangling"))
	os.Remove(filepath.Join(e.remote, "outside"))
	if rep, _ := e.run(plan.Both); rep.Failed() {
		t.Fatalf("deletes: %v", rep.Problems)
	}
	if exists(e.remote, "dangling") || exists(e.local, "outside") {
		t.Fatal("link deletes not synced")
	}
	if st := e.status(); len(st) != 0 {
		t.Fatalf("not in sync: %v", st)
	}
}

func TestSymlinkConflict(t *testing.T) {
	e := setup(t, "")
	link(t, e.remote, "l", "a")
	e.run(plan.Down)
	link(t, e.local, "l", "b")
	link(t, e.remote, "l", "c")
	if st := e.status(); st["l"] != "CONFLICT" {
		t.Fatalf("status: %v", st)
	}
	// Auto merge doesn't touch links.
	rep := e.runWith(plan.Both, syncer.AutoMerge, false)
	if readlink(e.local, "l") != "b" || readlink(e.remote, "l") != "c" || !rep.Failed() {
		t.Fatalf("auto merge touched a link conflict: %q %q %v", readlink(e.local, "l"), readlink(e.remote, "l"), rep.Problems)
	}
	if rep := e.runWith(plan.Both, syncer.Merge, false); !strings.Contains(strings.Join(rep.Problems, "\n"), "symlink") {
		t.Fatalf("merge: %v", rep.Problems)
	}
	if rep := e.runWith(plan.Both, syncer.Theirs, false); rep.Failed() || readlink(e.local, "l") != "c" {
		t.Fatalf("theirs: %q %v", readlink(e.local, "l"), rep.Problems)
	}
	// The replaced local link is kept in the history as a link.
	m, _ := filepath.Glob(filepath.Join(e.local, ".sgp", "history", "*", "l"))
	if len(m) != 1 {
		t.Fatalf("history: %v", m)
	}
	if target, _ := os.Readlink(m[0]); target != "b" {
		t.Fatalf("history link: %q", target)
	}
}

// A local symlinked directory is never written through, even if the remote
// side has a directory with content at that path.
func TestNoWriteThroughLocalLink(t *testing.T) {
	e := setup(t, "")
	elsewhere := t.TempDir()
	link(t, e.local, "d", elsewhere)
	write(t, e.remote, "d/x.txt", "x")
	rep, _ := e.run(plan.Down)
	if _, err := os.Stat(filepath.Join(elsewhere, "x.txt")); err == nil {
		t.Fatal("wrote through a local symlink")
	}
	if !rep.Failed() {
		t.Fatal("expected a problem report")
	}
}

// A remote symlinked directory is reported as a link, not descended, and
// never written through.
func TestNoWriteThroughRemoteLink(t *testing.T) {
	e := setup(t, "")
	os.MkdirAll(filepath.Join(e.srv.Root, "private"), 0o755)
	write(t, e.srv.Root, "private/secret.txt", "s")
	link(t, e.remote, "p", "../private")
	e.run(plan.Down)
	if readlink(e.local, "p") != "../private" {
		t.Fatalf("local p: %q", readlink(e.local, "p"))
	}
	if exists(e.local, "private") {
		t.Fatal("followed the remote link")
	}
	// Even a crafted local dir with the same name doesn't write through.
	os.Remove(filepath.Join(e.local, "p"))
	write(t, e.local, "p/secret.txt", "overwritten")
	rep, _ := e.run(plan.Up)
	if read(e.srv.Root, "private/secret.txt") != "s" {
		t.Fatal("wrote through the remote link")
	}
	if !rep.Failed() {
		t.Fatal("expected a problem report")
	}
}
