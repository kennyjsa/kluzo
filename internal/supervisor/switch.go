package supervisor

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/store"
)

// SwitchModel applies the triage action switch_model to a node: the next
// sessions of role in the node run on the fallback model of the role until the
// attempt ends, and model.switched is journaled. A role with no fallback model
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
	r, err := run(n)
	if err != nil {
		return err
	}
	to := ro.Fallback.Model
	in := core.SwitchModel{Role: role, Model: to}
	if to == "" {
		return s.decide(ctx, n, in, nil)
	}
	from := r.ModelFor(role, cmp.Or(ro.Model, s.cfg.Project.Config.Defaults.Model))
	payload, _ := json.Marshal(contracts.ModelSwitched{Role: role, From: from, To: to}) // plain data
	return s.decide(ctx, n, in, nil, store.Event{Kind: contracts.EventModelSwitched, Payload: payload})
}
