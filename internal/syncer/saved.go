package syncer

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
)

// SavedPlan is a plan written by `sgp plan` and executed by `sgp apply`.
type SavedPlan struct {
	Version    int           `json:"version"`
	Created    time.Time     `json:"created"`
	RemoteRoot string        `json:"remote_root"`
	Actions    []SavedAction `json:"actions"`
}

// SavedAction identifies an action and the exact versions it was planned for.
type SavedAction struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Dir    bool   `json:"dir,omitempty"`
	Local  string `json:"local,omitempty"`  // content hash, "" if absent
	Remote string `json:"remote,omitempty"` // content hash, "" if absent
	Reason string `json:"reason,omitempty"`
}

func hashOrEmpty(e *plan.Entry) string {
	if e == nil {
		return ""
	}
	if e.Type == plan.Dir {
		return "dir"
	}
	return e.Hash
}

func saved(a plan.Action) SavedAction {
	return SavedAction{Kind: a.Kind.String(), Path: a.Path, Dir: a.Dir, Local: hashOrEmpty(a.Local), Remote: hashOrEmpty(a.Remote), Reason: a.Reason}
}

// SavePlan writes the actionable part of pl to file.
func (s *Syncer) SavePlan(pl *plan.Plan, file string) error {
	sp := SavedPlan{Version: 1, Created: time.Now().UTC(), RemoteRoot: s.P.Config.Remote.Root}
	for _, a := range pl.Actions {
		if a.Kind == plan.Record || a.Kind == plan.Forget || a.Kind == plan.Hold || a.Kind == plan.Skip {
			continue
		}
		sp.Actions = append(sp.Actions, saved(a))
	}
	b, err := json.MarshalIndent(sp, "", "  ")
	if err != nil {
		return err
	}
	return project.WriteFileAtomic(file, append(b, '\n'), 0o644)
}

// LoadPlan reads a saved plan.
func (s *Syncer) LoadPlan(file string) (*SavedPlan, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var sp SavedPlan
	if err := json.Unmarshal(b, &sp); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if sp.RemoteRoot != s.P.Config.Remote.Root {
		return nil, fmt.Errorf("%s was made for remote root %q, this working copy uses %q", file, sp.RemoteRoot, s.P.Config.Remote.Root)
	}
	return &sp, nil
}

// Scope returns the paths of the saved plan.
func (sp *SavedPlan) Scope() plan.Scope {
	var out plan.Scope
	for _, a := range sp.Actions {
		out = append(out, a.Path)
	}
	return out
}

// Match keeps the actions of current that are exactly the saved ones (same
// kind and versions on both sides). Saved actions without an exact match
// are returned as stale.
func (sp *SavedPlan) Match(current *plan.Plan) (*plan.Plan, []SavedAction) {
	byPath := map[string]plan.Action{}
	for _, a := range current.Actions {
		byPath[a.Path] = a
	}
	out := &plan.Plan{}
	var stale []SavedAction
	for _, want := range sp.Actions {
		a, ok := byPath[want.Path]
		if ok && saved(a).Kind == want.Kind && hashOrEmpty(a.Local) == want.Local && hashOrEmpty(a.Remote) == want.Remote {
			out.Actions = append(out.Actions, a)
		} else {
			stale = append(stale, want)
		}
	}
	return out, stale
}
