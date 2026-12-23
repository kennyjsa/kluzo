package supervisor

import (
	"cmp"
	"context"
	"fmt"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// SwitchModel applies the triage action switch_model to a node: the next
// sessions of role in the node run on the fallback model of the role until the
// attempt ends (the decision journals model.switched). A role with no fallback model
// blocks the node ("sem modelo reserva").
func (s *Supervisor) SwitchModel(ctx context.Context, nodeID, role string) error {
	ro := s.cfg.Project.Roles[role]
	if ro == nil {
		return fmt.Errorf("role %s is not in the project", role)
	}
	n, err := s.node(ctx, nodeID)
	if err != nil {
		return err
	}
	return s.decide(ctx, n, core.SwitchModel{Role: role, Model: ro.Fallback.Model}, nil)
}

// roleModel is the model a role runs with before any switch: its own, else
// the project default.
func (s *Supervisor) roleModel(ro *config.Role) string {
	if ro.Model != "" {
		return ro.Model
	}
	return s.cfg.Project.Config.Defaults.Model
}

// runtimeFor is the runtime a role runs on: the one of its harness (its own,
// else the project default; after a switch_model, the one of its fallback)
// when Others has it, else Runtime.
func (s *Supervisor) runtimeFor(ro *config.Role, r core.Run) ports.Runtime {
	h := cmp.Or(ro.Harness, s.cfg.Project.Config.Defaults.Harness)
	if r.Switched != nil && r.Switched.Role == ro.Name {
		h = cmp.Or(ro.Fallback.Harness, h)
	}
	if rt := s.d.Others[string(h)]; rt != nil {
		return rt
	}
	return s.d.Runtime
}
