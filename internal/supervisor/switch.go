package supervisor

import (
	"context"
	"fmt"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/core"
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
