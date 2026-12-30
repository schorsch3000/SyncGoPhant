// Package plan compares the last-synced state with the local and remote
// trees and decides what to do for every path.
package plan

import (
	"crypto/sha1"
	"encoding/hex"
	"path"
	"sort"
	"strings"

	"github.com/schorsch3000/SyncGoPhant/internal/state"
)

// Entry types.
const (
	File    = 'f'
	Dir     = 'd'
	Symlink = 'l'
	Other   = 'o'
)

// Entry describes a path on one side.
type Entry struct {
	Type   byte
	Size   int64
	Mtime  int64 // local: ns, remote: s
	Hash   string
	Mode   string
	Target string // symlink target
	// GitHash is git's blob id of a remote file, only when asked for (snapshot).
	GitHash string
}

// LinkHash is the content hash of a symlink: it covers the target only, and
// the prefix keeps it distinct from any file hash, so a file replaced by a
// link (or the other way around) is a normal content change.
func LinkHash(target string) string {
	s := sha1.Sum([]byte(target))
	return "l:" + hex.EncodeToString(s[:])
}

// IsLink reports whether a hash is a symlink hash.
func IsLink(hash string) bool { return len(hash) > 2 && hash[:2] == "l:" }

// IsLink reports whether e is a symlink (false for nil).
func (e *Entry) IsLink() bool { return e != nil && e.Type == Symlink }

// Tree maps project-relative paths to entries.
type Tree map[string]Entry

// Kind is the action for a path.
type Kind int

const (
	Push         Kind = iota // upload local version
	Pull                     // download remote version
	DeleteRemote             // local deleted, delete remote
	DeleteLocal              // remote deleted, delete local
	MkdirRemote
	MkdirLocal
	RmdirRemote
	RmdirLocal
	Conflict
	Record // both sides agree, only update the state
	Forget // gone on both sides, drop from the state
	Skip   // unsupported entry (special file)
	Hold   // change not transferred because of the path's mode (informational)
)

var kindNames = map[Kind]string{
	Push: "push", Pull: "pull", DeleteRemote: "delete remote", DeleteLocal: "delete local",
	MkdirRemote: "mkdir remote", MkdirLocal: "mkdir local", RmdirRemote: "rmdir remote", RmdirLocal: "rmdir local",
	Conflict: "CONFLICT", Record: "record", Forget: "forget", Skip: "skip", Hold: "hold",
}

func (k Kind) String() string { return kindNames[k] }

// IsDelete reports whether the action removes something and needs confirmation.
func (k Kind) IsDelete() bool {
	return k == DeleteRemote || k == DeleteLocal || k == RmdirRemote || k == RmdirLocal
}

// Direction of an action.
type Direction int

const (
	Both Direction = iota
	Up
	Down
)

// Direction returns which sync direction the action belongs to.
func (k Kind) Direction() Direction {
	switch k {
	case Push, DeleteRemote, MkdirRemote, RmdirRemote:
		return Up
	case Pull, DeleteLocal, MkdirLocal, RmdirLocal:
		return Down
	}
	return Both
}

// Action is one planned step.
type Action struct {
	Kind   Kind
	Path   string
	Dir    bool
	Reason string // detail, e.g. "new", "modified both"
	Local  *Entry
	Remote *Entry
	Base   *state.File

	Backup   bool // keep the local version in the history before replacing it
	Explicit bool // chosen by the user (conflict resolution): no delete confirmation
}

// Size returns the bytes transferred by the action.
func (a Action) Size() int64 {
	switch {
	case a.Kind == Push && !a.Local.IsLink():
		return a.Local.Size
	case a.Kind == Pull && !a.Remote.IsLink():
		return a.Remote.Size
	}
	return 0
}

// IsLink reports whether the action writes a symlink.
func (a Action) IsLink() bool {
	return (a.Kind == Push && a.Local.IsLink()) || (a.Kind == Pull && a.Remote.IsLink())
}

// Plan is an ordered list of actions.
type Plan struct {
	Actions []Action
}

// Scope reports whether a path is selected. Scopes are project-relative
// paths; an empty list or "" selects everything.
type Scope []string

// Contains reports whether p is inside the scope.
func (s Scope) Contains(p string) bool {
	if len(s) == 0 {
		return true
	}
	for _, x := range s {
		if x == "" || p == x || strings.HasPrefix(p, x+"/") {
			return true
		}
	}
	return false
}

// Build compares base, local and remote and returns the plan for all paths
// in scope. Hashes decide; sizes and times are not used here.
func Build(base map[string]*state.File, local, remote Tree, scope Scope) *Plan {
	paths := map[string]struct{}{}
	for p := range base {
		paths[p] = struct{}{}
	}
	for p := range local {
		paths[p] = struct{}{}
	}
	for p := range remote {
		paths[p] = struct{}{}
	}

	byPath := map[string]*Action{}
	var dirs []string
	for p := range paths {
		if !scope.Contains(p) {
			continue
		}
		b := base[p]
		l, lok := local[p]
		r, rok := remote[p]
		isDir := (lok && l.Type == Dir) || (rok && r.Type == Dir) || (!lok && !rok && b != nil && b.IsDir())
		if isDir {
			// Type clash: directory on one side, something else on the other.
			if (lok && l.Type != Dir) || (rok && r.Type != Dir) {
				what := "file"
				if (lok && l.Type == Symlink) || (rok && r.Type == Symlink) {
					what = "symlink"
				}
				byPath[p] = newAction(Conflict, p, what+" vs directory", b, l, lok, r, rok)
				continue
			}
			dirs = append(dirs, p)
			continue
		}
		if a := fileAction(p, b, l, lok, r, rok); a != nil {
			byPath[p] = a
		}
	}

	// Directories, deepest first, so children are decided before parents.
	sort.Slice(dirs, func(i, j int) bool {
		return depth(dirs[i]) > depth(dirs[j]) || (depth(dirs[i]) == depth(dirs[j]) && dirs[i] < dirs[j])
	})
	children := childIndex(paths)
	for _, p := range dirs {
		b := base[p]
		if b != nil && !b.IsDir() {
			b = nil
		}
		_, lok := local[p]
		_, rok := remote[p]
		var k Kind = -1
		reason := ""
		switch {
		case lok && rok:
			if b == nil {
				k = Record
			}
		case lok:
			k, reason = MkdirRemote, "new"
			if b != nil {
				k, reason = RmdirLocal, "deleted remote"
				if remains(children[p], byPath, local, true) {
					k, reason = MkdirRemote, "deleted remote, but local content remains"
				}
			}
		case rok:
			k, reason = MkdirLocal, "new"
			if b != nil {
				k, reason = RmdirRemote, "deleted local"
				if remains(children[p], byPath, remote, false) {
					k, reason = MkdirLocal, "deleted local, but remote content remains"
				}
			}
		default:
			if b != nil {
				k = Forget
			}
		}
		if k >= 0 {
			a := newAction(k, p, reason, b, local[p], lok, remote[p], rok)
			a.Dir = true
			byPath[p] = a
		}
	}

	pl := &Plan{}
	for _, a := range byPath {
		pl.Actions = append(pl.Actions, *a)
	}
	pl.sort()
	return pl
}

func fileAction(p string, b *state.File, l Entry, lok bool, r Entry, rok bool) *Action {
	if b != nil && b.IsDir() {
		b = nil
	}
	content := func(t byte) bool { return t == File || t == Symlink }
	if (lok && !content(l.Type)) || (rok && !content(r.Type)) {
		return newAction(Skip, p, "not a regular file", b, l, lok, r, rok)
	}
	if rok && r.Type == Symlink && r.Hash == "" {
		return newAction(Skip, p, "symlink; the helper on the server is too old to sync symlinks (sgp helper update)", b, l, lok, r, rok)
	}
	mk := func(k Kind, reason string) *Action { return newAction(k, p, reason, b, l, lok, r, rok) }
	switch {
	case lok && rok:
		if l.Hash == r.Hash {
			if b == nil || b.Hash != l.Hash {
				return mk(Record, "identical")
			}
			return nil
		}
		if b == nil {
			return mk(Conflict, "added both")
		}
		lc, rc := l.Hash != b.Hash, r.Hash != b.Hash
		switch {
		case lc && !rc:
			return mk(Push, "modified")
		case !lc && rc:
			return mk(Pull, "modified")
		default:
			return mk(Conflict, "modified both")
		}
	case lok:
		if b == nil {
			return mk(Push, "new")
		}
		if l.Hash == b.Hash {
			return mk(DeleteLocal, "deleted remote")
		}
		return mk(Conflict, "modified local, deleted remote")
	case rok:
		if b == nil {
			return mk(Pull, "new")
		}
		if r.Hash == b.Hash {
			return mk(DeleteRemote, "deleted local")
		}
		return mk(Conflict, "deleted local, modified remote")
	case b != nil:
		return mk(Forget, "deleted both")
	}
	return nil
}

func newAction(k Kind, p, reason string, b *state.File, l Entry, lok bool, r Entry, rok bool) *Action {
	a := &Action{Kind: k, Path: p, Reason: reason, Base: b}
	if lok {
		a.Local = &l
	}
	if rok {
		a.Remote = &r
	}
	return a
}

// remains reports whether any child path will still exist on the given side
// after the plan ran.
func remains(kids []string, byPath map[string]*Action, side Tree, localSide bool) bool {
	for _, c := range kids {
		a, planned := byPath[c]
		_, exists := side[c]
		if !planned {
			if exists {
				return true
			}
			continue
		}
		switch a.Kind {
		case DeleteLocal, RmdirLocal:
			if localSide {
				continue
			}
		case DeleteRemote, RmdirRemote:
			if !localSide {
				continue
			}
		case Pull, MkdirLocal:
			if localSide {
				return true
			}
		case Push, MkdirRemote:
			if !localSide {
				return true
			}
		case Forget:
			continue
		}
		if exists {
			return true
		}
	}
	return false
}

func childIndex(paths map[string]struct{}) map[string][]string {
	idx := map[string][]string{}
	for p := range paths {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			idx[d] = append(idx[d], p)
		}
	}
	return idx
}

func depth(p string) int { return strings.Count(p, "/") }

func (pl *Plan) sort() {
	sort.SliceStable(pl.Actions, func(i, j int) bool { return pl.Actions[i].Path < pl.Actions[j].Path })
}

// Filter returns the actions matching keep.
func (pl *Plan) Filter(keep func(Action) bool) *Plan {
	out := &Plan{}
	for _, a := range pl.Actions {
		if keep(a) {
			out.Actions = append(out.Actions, a)
		}
	}
	return out
}

// ForDirection keeps actions of direction d plus direction-neutral ones.
func (pl *Plan) ForDirection(d Direction) *Plan {
	return pl.Filter(func(a Action) bool {
		ad := a.Kind.Direction()
		return d == Both || ad == Both || ad == d
	})
}

// Count returns the number of actions of kind k.
func (pl *Plan) Count(k Kind) int {
	n := 0
	for _, a := range pl.Actions {
		if a.Kind == k {
			n++
		}
	}
	return n
}
