package gitx

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestImportAndTree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := filepath.Join(t.TempDir(), "r.git")
	if _, err := Open(dir); err == nil {
		t.Fatal("missing repo opened")
	}
	r, err := InitBare(dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	if h, err := r.Head("main"); err != nil || h != "" {
		t.Fatalf("empty head: %q %v", h, err)
	}
	commit := func(parent string, changes ...Change) string {
		t.Helper()
		im, err := r.Import()
		if err != nil {
			t.Fatal(err)
		}
		for i := range changes {
			if changes[i].Inline != nil && changes[i].Mode == "100644" && changes[i].Path != "empty" {
				m, _, err := im.Blob(int64(len(changes[i].Inline)), strings.NewReader(string(changes[i].Inline)))
				if err != nil {
					t.Fatal(err)
				}
				changes[i].Mark, changes[i].Inline = m, nil
			}
		}
		if err := im.Commit(Commit{Branch: "main", Parent: parent, Name: "t", Email: "t@x", When: time.Unix(1700000000, 0), Message: "m\n", Changes: changes}); err != nil {
			t.Fatal(err)
		}
		if err := im.Close(false); err != nil {
			t.Fatal(err)
		}
		h, _ := r.Head("main")
		return h
	}
	weird := "dir/we\"ird\nname"
	c1 := commit("",
		Change{Path: "a.txt", Mode: "100644", Inline: []byte("hello\n")},
		Change{Path: weird, Mode: "100644", Inline: []byte("x")},
		Change{Path: "link", Mode: "120000", Inline: []byte("a.txt")},
		Change{Path: "empty", Mode: "100644", Inline: []byte{}},
	)
	tree, err := r.Tree(c1)
	if err != nil {
		t.Fatal(err)
	}
	if tree["a.txt"].Hash != BlobHash([]byte("hello\n")) || tree["a.txt"].Hash != "ce013625030ba8dba906f756967f9e9ca394464a" {
		t.Fatalf("a.txt: %+v", tree["a.txt"])
	}
	if tree["link"].Mode != "120000" || tree[weird].Hash == "" || tree["empty"].Hash != BlobHash(nil) {
		t.Fatalf("tree: %+v", tree)
	}
	c2 := commit(c1, Change{Path: "a.txt", Delete: true}, Change{Path: "dir", Delete: true})
	tree, _ = r.Tree(c2)
	if len(tree) != 2 {
		t.Fatalf("after delete: %+v", tree)
	}
	// A stale parent is refused: refs only move forward.
	im, _ := r.Import()
	im.Commit(Commit{Branch: "main", Parent: c1, Name: "t", Email: "t@x", When: time.Now(), Message: "x\n", Changes: []Change{{Path: "b", Mode: "100644", Inline: []byte("b")}}})
	if err := im.Close(false); err == nil {
		t.Fatal("non-fast-forward accepted")
	}
	if h, _ := r.Head("main"); h != c2 {
		t.Fatal("branch moved")
	}
	unlock, err := r.Lock("x.lock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Lock("x.lock"); err == nil {
		t.Fatal("double lock")
	}
	unlock()
}
