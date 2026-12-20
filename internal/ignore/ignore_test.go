package ignore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPatterns(t *testing.T) {
	m := New("")
	m.AddRules("", ".sgpignore", []string{
		"# comment",
		"*.log",
		"!keep.log",
		"/top.txt",
		"cache/",
		"docs/**/*.pdf",
		"build/**",
		"a/b",
		"[Tt]emp?",
		`\#hash`,
		"trailing   ",
	})
	m.AddRules("sub", "sub/.sgpignore", []string{"local.txt", "/anchored", "!*.log"})

	cases := []struct {
		path  string
		dir   bool
		want  bool
		label string
	}{
		{"x.log", false, true, "basename glob"},
		{"deep/dir/x.log", false, true, "basename at depth"},
		{"keep.log", false, false, "negation"},
		{"top.txt", false, true, "anchored"},
		{"sub/top.txt", false, false, "anchored only at root"},
		{"cache", true, true, "dir only"},
		{"cache", false, false, "dir only does not match file"},
		{"cache/x.php", false, true, "inside ignored dir"},
		{"x/cache/y", false, true, "nested ignored dir"},
		{"docs/a/b/c.pdf", false, true, "double star middle"},
		{"docs/c.pdf", false, true, "double star zero dirs"},
		{"build", true, false, "x/** does not match x"},
		{"build/out.js", false, true, "x/** matches content"},
		{"a/b", false, true, "path pattern"},
		{"z/a/b", false, false, "path pattern anchored"},
		{"Temp1", false, true, "class and ?"},
		{"#hash", false, true, "escaped hash"},
		{"trailing", false, true, "trailing spaces"},
		{"sub/local.txt", false, true, "nested file"},
		{"local.txt", false, false, "nested rule not above"},
		{"sub/anchored", false, true, "nested anchored"},
		{"sub/x/anchored", false, false, "nested anchored only there"},
		{"sub/x.log", false, false, "nested negation overrides parent"},
		{".sgpignore", false, true, "built-in"},
		{"sub/.sgpignore", false, true, "built-in nested"},
		{".sgp", true, true, "built-in state dir"},
	}
	for _, c := range cases {
		if got := m.Ignored(c.path, c.dir); got != c.want {
			t.Errorf("%s: Ignored(%q, %v) = %v, want %v (%+v)", c.label, c.path, c.dir, got, c.want, m.Match(c.path, c.dir))
		}
	}
}

func TestParentExcludedCannotBeReincluded(t *testing.T) {
	m := New("")
	m.AddRules("", ".sgpignore", []string{"vendor/", "!vendor/keep.php"})
	if !m.Ignored("vendor/keep.php", false) {
		t.Fatal("file in excluded dir must stay ignored")
	}
	if mt := m.Match("vendor/keep.php", false); mt.Path != "vendor" || mt.Line != 1 {
		t.Fatalf("match should point at parent rule: %+v", mt)
	}
}

func TestFilesOnDisk(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "a", "b"), 0o755)
	os.MkdirAll(filepath.Join(root, "nested", ".sgp"), 0o755)
	os.WriteFile(filepath.Join(root, ".sgpignore"), []byte("*.tmp\n"), 0o644)
	os.WriteFile(filepath.Join(root, "a", ".sgpignore"), []byte("!x.tmp\nb/\n"), 0o644)
	m := New(root)
	if !m.Ignored("y.tmp", false) || m.Ignored("a/x.tmp", false) || !m.Ignored("a/b/z.php", false) {
		t.Fatal("on-disk rules not applied")
	}
	mt := m.Match("a/b", true)
	if mt.Source != "a/.sgpignore" || mt.Line != 2 {
		t.Fatalf("source: %+v", mt)
	}
	if !m.Ignored("nested", true) {
		t.Fatal("nested working copy not ignored")
	}
}
