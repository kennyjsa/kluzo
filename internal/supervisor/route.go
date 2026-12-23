package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// routed reports whether the journal already has the node.routed of the node:
// the router runs once per node, and a retried session effect does not run it
// again.
func (s *Supervisor) routed(ctx context.Context, n store.NodeRow) (bool, error) {
	evs, err := s.d.DB.NodeEvents(ctx, n.ID)
	if err != nil {
		return false, err
	}
	for _, e := range evs {
		if e.Kind == contracts.EventNodeRouted {
			return true, nil
		}
	}
	return false, nil
}

// planned is what the plan runs the node with: the models of the implementer
// and the reviewer on the harness of the runtime.
func (s *Supervisor) planned() contracts.RoutePair {
	choice := func(role string) contracts.RouteChoice {
		c := contracts.RouteChoice{Harness: s.d.Runtime.Name()}
		if ro := s.cfg.Project.Roles[role]; ro != nil {
			c.Model, c.Harness = s.roleModel(ro), s.runtimeFor(ro, core.Run{}).Name()
		}
		return c
	}
	return contracts.RoutePair{Implementer: choice(core.RoleImplementer), Reviewer: choice(core.RoleReviewer)}
}

// route runs the router role once for the node, in its worktree, and journals
// node.routed with the suggestion, or with the reason there is none. The node
// runs with the model of the plan whatever the router does: only a workspace
// that left running (the error) or a session that tampered with the repository
// (done.Tampered, with the detail returned) stop the node.
func (s *Supervisor) route(ctx context.Context, f store.Effect, runNo int, n store.NodeRow, r core.Run, left int64, done *core.SessionDone) (string, error) {
	ev := contracts.NodeRouted{Planned: s.planned()}
	st := core.FlowStep{ID: contracts.RouterRole, Kind: core.StepRole, Role: contracts.RouterRole}
	res, _, err := s.play(ctx, sessionOf(f)+"_router", n, r, st, runNo, left, nil, done)
	var stop *stopped
	switch {
	case errors.As(err, &stop), ctx.Err() != nil:
		return "", err
	case err != nil:
		ev.Error = "the router did not run: " + err.Error()
	case res.State != ports.StateFinished:
		ev.Error = fmt.Sprintf("the router did not deliver (%s): %s", res.Cause, res.Detail)
	default:
		var sg contracts.RouteSuggestion
		if err := json.Unmarshal(res.Raw, &sg); err != nil {
			ev.Error = "the route-result is not readable: " + err.Error()
		} else {
			ev.Suggestion = &sg
		}
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return "", err
	}
	return res.Detail, s.append(ctx, store.Event{Kind: contracts.EventNodeRouted, NodeID: n.ID, Payload: body})
}
