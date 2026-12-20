package syncer

import (
	"github.com/schorsch3000/SyncGoPhant/internal/ignore"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
)

// applyModes adapts the plan to pull-only and push-only rules: changes in
// the forbidden direction are held, conflicts are decided for the
// authoritative side.
func (s *Syncer) applyModes(pl *plan.Plan) {
	for i, a := range pl.Actions {
		mode, _ := s.Ignore.Mode(a.Path, a.Dir)
		switch mode {
		case ignore.ModePullOnly:
			pl.Actions[i] = pullOnly(a)
		case ignore.ModePushOnly:
			pl.Actions[i] = pushOnly(a)
		}
	}
}

func hold(a plan.Action, why string) plan.Action {
	a.Kind, a.Reason = plan.Hold, why
	return a
}

func pullOnly(a plan.Action) plan.Action {
	if a.Kind.Direction() == plan.Up {
		return hold(a, "local change not uploaded (pull-only)")
	}
	if a.Kind != plan.Conflict {
		return a
	}
	switch classify(a) {
	case caseBoth:
		a.Kind, a.Backup = plan.Pull, true
	case caseLocalOnly:
		a.Kind = plan.DeleteLocal
	case caseRemoteOnly:
		a.Kind = plan.Pull
	default:
		return a
	}
	a.Reason = "remote wins (pull-only)"
	return a
}

func pushOnly(a plan.Action) plan.Action {
	if a.Kind.Direction() == plan.Down {
		return hold(a, "remote change not downloaded (push-only)")
	}
	if a.Kind != plan.Conflict {
		return a
	}
	switch classify(a) {
	case caseBoth, caseLocalOnly:
		a.Kind = plan.Push
	case caseRemoteOnly:
		a.Kind = plan.DeleteRemote
	default:
		return a
	}
	a.Reason = "local wins (push-only)"
	return a
}
