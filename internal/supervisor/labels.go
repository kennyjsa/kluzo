package supervisor

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// watchProposalLabels reads, at most once per poll interval, the labels
// applied in the milestone since the last read, and decides the pending
// proposals that a kluzo/approve-<id> or kluzo/reject-<id> label names. The
// label counts only when who applied it is one of tracker.operators (the
// people who may decide through the tracker); any other is ignored and
// logged. A failure to read is logged and tried again at the next interval.
func (s *Supervisor) watchProposalLabels(ctx context.Context, w *store.WorkspaceRow) {
	if w.MilestoneRef == "" || !w.State.Active() {
		return
	}
	interval := s.cfg.Project.Config.Tracker.PollInterval
	if interval == 0 {
		interval = defaultPollInterval
	}
	now := s.d.Clock.Now()
	if !s.labelsPolled.IsZero() && now.Sub(s.labelsPolled) < interval {
		return
	}
	s.labelsPolled = now
	changes, cursor, err := s.d.Tracker.Changes(ctx, w.MilestoneRef, s.labelCursor)
	if err != nil {
		s.d.Log.Warn("could not read the label changes of the milestone", "milestone", w.MilestoneRef, "err", err)
		return
	}
	s.labelCursor = cursor
	for _, c := range changes {
		if c.Kind != ports.ChangeLabeled {
			continue
		}
		if short, approve, ok := core.ParseProposalLabel(c.Label); ok {
			s.decideByLabel(ctx, c, short, approve)
		}
	}
}

// decideByLabel applies one decision label to the pending proposal it names.
func (s *Supervisor) decideByLabel(ctx context.Context, c ports.Change, short string, approve bool) {
	ps, err := s.d.DB.Proposals(ctx)
	if err != nil {
		s.d.Log.Warn("could not read the proposals", "err", err)
		return
	}
	i := slices.IndexFunc(ps, func(p store.ProposalRow) bool {
		return p.State == contracts.ProposalPending && core.ProposalShortID(p.ID) == short
	})
	if i < 0 {
		return // not a pending proposal of this workspace
	}
	p := ps[i]
	operators := s.cfg.Project.Config.Tracker.Operators
	if !slices.ContainsFunc(operators, func(o string) bool { return strings.EqualFold(o, c.Actor) }) {
		s.d.Log.Warn("decision label ignored: who applied it is not in tracker.operators",
			"proposal", p.ID, "label", c.Label, "issue", c.IssueRef, "actor", c.Actor)
		return
	}
	err = DecideProposal(ctx, s.d.DB, s.d.IDs, s.d.Clock, s.cfg.Project, p.ID, approve, c.Actor)
	if err != nil && !errors.Is(err, core.ErrInvalidTransition) && !errors.Is(err, store.ErrNotFound) {
		s.d.Log.Warn("decision label not applied", "proposal", p.ID, "label", c.Label, "err", err)
	}
}
