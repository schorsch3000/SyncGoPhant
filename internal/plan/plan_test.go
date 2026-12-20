package plan

import (
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/state"
)

func f(h string) Entry { return Entry{Type: File, Hash: h} }
func d() Entry         { return Entry{Type: Dir} }
func bf(h string) *state.File {
	return &state.File{Hash: h}
}
func bd() *state.File { return &state.File{Type: "dir"} }

func kinds(pl *Plan) map[string]string {
	m := map[string]string{}
	for _, a := range pl.Actions {
		m[a.Path] = a.Kind.String() + ":" + a.Reason
	}
	return m
}

func TestFileClassification(t *testing.T) {
	base := map[string]*state.File{
		"same": bf("1"), "lmod": bf("1"), "rmod": bf("1"), "both": bf("1"), "bothsame": bf("1"),
		"ldel": bf("1"), "rdel": bf("1"), "ldel_rmod": bf("1"), "lmod_rdel": bf("1"), "gone": bf("1"),
	}
	local := Tree{
		"same": f("1"), "lmod": f("2"), "rmod": f("1"), "both": f("2"), "bothsame": f("2"),
		"rdel": f("1"), "lmod_rdel": f("2"), "lnew": f("9"), "newsame": f("5"), "newdiff": f("6"),
	}
	remote := Tree{
		"same": f("1"), "lmod": f("1"), "rmod": f("3"), "both": f("3"), "bothsame": f("2"),
		"ldel": f("1"), "ldel_rmod": f("3"), "rnew": f("8"), "newsame": f("5"), "newdiff": f("7"),
	}
	want := map[string]string{
		"lmod":      "push:modified",
		"rmod":      "pull:modified",
		"both":      "CONFLICT:modified both",
		"bothsame":  "record:identical",
		"ldel":      "delete remote:deleted local",
		"rdel":      "delete local:deleted remote",
		"ldel_rmod": "CONFLICT:deleted local, modified remote",
		"lmod_rdel": "CONFLICT:modified local, deleted remote",
		"gone":      "forget:deleted both",
		"lnew":      "push:new",
		"rnew":      "pull:new",
		"newsame":   "record:identical",
		"newdiff":   "CONFLICT:added both",
	}
	got := kinds(Build(base, local, remote, nil))
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s: got %q want %q", p, got[p], w)
		}
	}
	if _, ok := got["same"]; ok {
		t.Errorf("unchanged path planned: %s", got["same"])
	}
	if len(got) != len(want) {
		t.Errorf("extra actions: %v", got)
	}
}

func TestDirectories(t *testing.T) {
	base := map[string]*state.File{
		"kept": bd(), "rgone": bd(), "lgone": bd(), "rgone_lnew": bd(), "rgone_lnew/x": nil,
		"bothgone": bd(),
	}
	delete(base, "rgone_lnew/x")
	local := Tree{
		"kept": d(), "rgone": d(), "lnewdir": d(), "rgone_lnew": d(), "rgone_lnew/x": f("1"),
		"clash": d(),
	}
	remote := Tree{
		"kept": d(), "lgone": d(), "rnewdir": d(), "clash": f("1"),
	}
	want := map[string]string{
		"rgone":        "rmdir local:deleted remote",
		"lgone":        "rmdir remote:deleted local",
		"lnewdir":      "mkdir remote:new",
		"rnewdir":      "mkdir local:new",
		"rgone_lnew":   "mkdir remote:deleted remote, but local content remains",
		"rgone_lnew/x": "push:new",
		"bothgone":     "forget:",
		"clash":        "CONFLICT:file vs directory",
	}
	got := kinds(Build(base, local, remote, nil))
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s: got %q want %q", p, got[p], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("extra actions: %v", got)
	}
}

func TestRmdirWithDeletedContent(t *testing.T) {
	base := map[string]*state.File{"a": bd(), "a/x": bf("1"), "a/b": bd()}
	local := Tree{"a": d(), "a/x": f("1"), "a/b": d()}
	remote := Tree{}
	got := kinds(Build(base, local, remote, nil))
	if got["a"] != "rmdir local:deleted remote" || got["a/b"] != "rmdir local:deleted remote" || got["a/x"] != "delete local:deleted remote" {
		t.Fatalf("got %v", got)
	}
}

func TestScope(t *testing.T) {
	local := Tree{"src/a": f("1"), "srcx/b": f("1"), "other": f("1")}
	got := kinds(Build(nil, local, Tree{}, Scope{"src"}))
	if len(got) != 1 || got["src/a"] == "" {
		t.Fatalf("scope: %v", got)
	}
}
