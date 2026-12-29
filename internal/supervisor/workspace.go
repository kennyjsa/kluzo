package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// The operations of a person on a workspace, from outside the loop of the
// supervisor (the CLI): create it from a plan, approve the plan, pause and
// resume. Each is one transaction with the effects of its move, so the loop
// only has to run them.

// journal is a supervisor reduced to what writes the journal: the store, the
// clock and the ids.
func journal(db *store.DB, gen *ids.Generator, clk clock.Clock) *Supervisor {
	return &Supervisor{d: Deps{DB: db, IDs: gen, Clock: clk}}
}

// MoveWorkspace applies a workspace trigger from outside the loop of the
// supervisor (the pause and the resume of a person), with the effects of the
// move, in one transaction.
func MoveWorkspace(ctx context.Context, db *store.DB, gen *ids.Generator, clk clock.Clock, trigger core.WorkspaceTrigger) error {
	return journal(db, gen, clk).moveWorkspace(ctx, trigger)
}

// ErrBudgetRequired means a workspace paused for its budget resumes only with
// a budget.
var ErrBudgetRequired = errors.New("the milestone is paused for its budget")

// ErrBudgetTooLow means the new budget does not exceed what the milestone spent.
var ErrBudgetTooLow = errors.New("the new budget does not exceed what the milestone spent")

// Resumption is the resume of a person: the new budget of the milestone in
// micro-dollars (0: keep it) and who resumes.
type Resumption struct {
	BudgetUSDMicros int64
	By              string
}

// ResumeWorkspace resumes a paused workspace (kluzo resume). A new budget
// must exceed what the milestone spent; it is journaled with who raised it
// (budget.raised) in the transaction of the resume. A workspace paused for its
// budget does not resume without one.
func ResumeWorkspace(ctx context.Context, db *store.DB, gen *ids.Generator, clk clock.Clock, r Resumption) error {
	s := journal(db, gen, clk)
	return db.Tx(ctx, func(t *store.Tx) error {
		spent, limit, err := t.WorkspaceCost()
		if err != nil {
			return err
		}
		reason, err := t.PauseReason()
		if err != nil {
			return err
		}
		switch {
		case reason == core.PauseBudget && r.BudgetUSDMicros == 0:
			return fmt.Errorf("%w (US$ %.2f spent of US$ %.2f): resume with --budget <usd>, more than the spent", ErrBudgetRequired, config.USD(spent), config.USD(limit))
		case r.BudgetUSDMicros != 0 && r.BudgetUSDMicros <= spent:
			return fmt.Errorf("%w: US$ %.2f spent, asked for US$ %.2f", ErrBudgetTooLow, config.USD(spent), config.USD(r.BudgetUSDMicros))
		}
		if r.BudgetUSDMicros != 0 {
			h, err := s.header()
			if err != nil {
				return err
			}
			body, _ := json.Marshal(contracts.BudgetRaised{FromUSDMicros: limit, USDMicros: r.BudgetUSDMicros, By: r.By}) // plain data
			if _, err := t.Append(store.Event{Header: h, Kind: contracts.EventBudgetRaised, Payload: body}); err != nil {
				return err
			}
		}
		h, err := s.header()
		if err != nil {
			return err
		}
		return s.transitionWorkspace(t, core.TriggerResume, h, "")
	})
}

// NewWorkspace is a workspace created from an approved-to-be plan.
type NewWorkspace struct {
	Created contracts.WorkspaceCreated
	Nodes   []NewNode
	// Edges join issue references of Nodes.
	Edges []core.Edge
	// Context are the items of context kluzo plan froze into the workspace.
	Context []contracts.ContextFrozen
}

// NewNode is a node of a new workspace.
type NewNode struct {
	ID    string // nd_<ulid>
	Added contracts.NodeAdded
}

// CreateWorkspace journals a workspace created with its plan (kluzo plan):
// workspace.created, the move to awaiting_approval with git.milestone, the
// nodes and the edges, in one transaction.
func CreateWorkspace(ctx context.Context, db *store.DB, gen *ids.Generator, clk clock.Clock, w NewWorkspace) error {
	s := journal(db, gen, clk)
	byRef := map[string]string{}
	for _, n := range w.Nodes {
		byRef[n.Added.IssueRef] = n.ID
	}
	return db.Tx(ctx, func(t *store.Tx) error {
		appendEvent := func(kind, node string, payload any) error {
			h, err := s.header()
			if err != nil {
				return err
			}
			body, _ := json.Marshal(payload) // plain data
			_, err = t.Append(store.Event{Header: h, Kind: kind, NodeID: node, Payload: body})
			return err
		}
		if err := appendEvent(contracts.EventWorkspaceCreated, "", w.Created); err != nil {
			return err
		}
		for _, c := range w.Context {
			if err := appendEvent(contracts.EventContextFrozen, "", c); err != nil {
				return err
			}
		}
		h, err := s.header()
		if err != nil {
			return err
		}
		if err := s.transitionWorkspace(t, core.TriggerCreateWithPlan, h, ""); err != nil {
			return err
		}
		for _, n := range w.Nodes {
			if err := appendEvent(contracts.EventNodeAdded, n.ID, n.Added); err != nil {
				return err
			}
		}
		for _, e := range w.Edges {
			if e.Source != core.EdgeSourcePlan && e.Source != core.EdgeSourceTracker {
				return fmt.Errorf("edge %s → %s: source %q is neither %s nor %s", e.From, e.To, e.Source, core.EdgeSourcePlan, core.EdgeSourceTracker)
			}
			from, to := byRef[e.From], byRef[e.To]
			if from == "" || to == "" {
				return fmt.Errorf("edge %s → %s: a node is not in the plan", e.From, e.To)
			}
			if err := appendEvent(contracts.EventEdgeAdded, "", contracts.EdgeAdded{From: from, To: to, Kind: string(e.Kind), Source: e.Source}); err != nil {
				return err
			}
		}
		return nil
	})
}

// PlanApproval is the approval of the plan of a workspace by a person.
type PlanApproval struct {
	Approved contracts.PlanApproved
	Path     string // the plan file, relative to the repository
	Content  []byte // the plan as written; approved_by and approved_at are added to it
	// SyncDependencies are the edges only the plan has (issue references):
	// each issue they point to gets a tracker.set_dependencies effect.
	SyncDependencies []core.Edge
}

// ApprovePlan journals plan.approved with the commit of the plan on the
// milestone branch (git.plan), one tracker.set_dependencies per issue with a
// plan-only edge, and the first orch/* label of each node, and
// moves the workspace to approved, in one transaction (kluzo approve). The loop starts the workspace once the
// milestone branch is ready.
func ApprovePlan(ctx context.Context, db *store.DB, gen *ids.Generator, clk clock.Clock, a PlanApproval) error {
	s := journal(db, gen, clk)
	snap, err := db.Snapshot(ctx)
	if err != nil {
		return err
	}
	return db.Tx(ctx, func(t *store.Tx) error {
		h, err := s.header()
		if err != nil {
			return err
		}
		// The committed plan says who approved it and when, as plan.approved does.
		content := config.StampPlan(a.Content, a.Approved.By, h.TS)
		specs, err := s.effectSpecs(h, "", "", []core.Effect{{Kind: core.EffectCommitPlan, Key: "plan", Path: a.Path, Body: string(content),
			Title: fmt.Sprintf("docs(plan): approve plan v%d", a.Approved.PlanVersion)}})
		if err != nil {
			return err
		}
		labels, err := s.approvalLabels(snap, h)
		if err != nil {
			return err
		}
		specs = append(specs, labels...)
		deps, err := s.approvalDependencies(snap, h, a.SyncDependencies)
		if err != nil {
			return err
		}
		specs = append(specs, deps...)
		body, _ := json.Marshal(a.Approved) // plain data
		if _, err := t.Append(store.Event{Header: h, Kind: contracts.EventPlanApproved, Payload: body}, specs...); err != nil {
			return err
		}
		th, err := s.header()
		if err != nil {
			return err
		}
		return s.transitionWorkspace(t, core.TriggerPlanApproved, th, "")
	})
}

// RetryEffects returns failed effects to pending, with their runs zeroed and
// the same idempotency key, and journals effect.retried for each, in one
// transaction (kluzo effect retry, data-model.md).
func RetryEffects(ctx context.Context, db *store.DB, gen *ids.Generator, clk clock.Clock, effects []string, by string) error {
	s := journal(db, gen, clk)
	return db.Tx(ctx, func(t *store.Tx) error {
		for _, id := range effects {
			kind, payload, err := t.RequeueEffect(id)
			if err != nil {
				return err
			}
			var p effectPayload
			_ = json.Unmarshal(payload, &p) // best effort: the node of the event, as effect.failed
			h, err := s.header()
			if err != nil {
				return err
			}
			body, _ := json.Marshal(contracts.EffectRetried{EffectID: id, Kind: kind, By: by}) // plain data
			if _, err := t.Append(store.Event{Header: h, Kind: contracts.EventEffectRetried, NodeID: p.Node, Payload: body}); err != nil {
				return err
			}
		}
		return nil
	})
}

// approvalLabels are the tracker.set_label effects of the approval of the
// plan: the first orch/* label of each node, without a comment.
func (s *Supervisor) approvalLabels(snap store.Snapshot, h store.Header) ([]store.EffectSpec, error) {
	g, err := snapshotGraph(snap)
	if err != nil {
		return nil, err
	}
	var specs []store.EffectSpec
	for _, l := range g.ApprovalLabels() {
		n, err := snap.NodeByIssue(l.Node)
		if err != nil {
			return nil, err
		}
		spec, err := s.effectSpecs(h, n.ID, n.IssueRef, []core.Effect{{Kind: core.EffectLabel, Key: "label-" + n.IssueRef, Label: l.Label}})
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec...)
	}
	return specs, nil
}

// approvalDependencies are the tracker.set_dependencies effects of the
// approval: one per issue that has an edge only the plan has.
func (s *Supervisor) approvalDependencies(snap store.Snapshot, h store.Header, planOnly []core.Edge) ([]store.EffectSpec, error) {
	var issues []string
	for _, e := range planOnly {
		if !slices.Contains(issues, e.To) {
			issues = append(issues, e.To)
		}
	}
	slices.Sort(issues)
	var specs []store.EffectSpec
	for _, issue := range issues {
		n, err := snap.NodeByIssue(issue)
		if err != nil {
			return nil, err
		}
		spec, err := s.effectSpecs(h, n.ID, issue, []core.Effect{{Kind: core.EffectSetDependencies, Key: "deps-" + issue}})
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec...)
	}
	return specs, nil
}

// setDependencies runs tracker.set_dependencies: every incoming edge of the
// issue, the plan's and the tracker's, written with what the tracker holds
// already, so nothing is removed and a repeat changes nothing.
func (s *Supervisor) setDependencies(ctx context.Context, p effectPayload) error {
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil {
		return err
	}
	deps, err := s.d.Tracker.Dependencies(ctx, p.Issue)
	if err != nil {
		return err
	}
	for _, e := range snap.Edges {
		if e.To != p.Node || e.Kind != string(contracts.EdgeBlocks) && e.Kind != string(contracts.EdgeContract) {
			continue
		}
		from, err := snap.Node(e.From)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(deps, func(d ports.Dependency) bool { return d.FromRef == from.IssueRef && string(d.Kind) == e.Kind }) {
			deps = append(deps, ports.Dependency{FromRef: from.IssueRef, ToRef: p.Issue, Kind: contracts.EdgeKind(e.Kind)})
		}
	}
	return s.d.Tracker.SetDependencies(ctx, p.Issue, deps)
}

// commitPlan runs git.plan: the approved plan, committed on the milestone
// branch and pushed.
func (s *Supervisor) commitPlan(ctx context.Context, p effectPayload) error {
	if _, err := s.syncMilestone(ctx); err != nil {
		return err
	}
	if _, err := s.d.Git.CommitFile(ctx, s.cfg.Repo, s.cfg.Branch, p.Do.Path, []byte(p.Do.Body), p.Do.Title); err != nil {
		return err
	}
	return s.push(ctx, branchRef(s.cfg.Branch)+":"+branchRef(s.cfg.Branch))
}

// person is a supervisor reduced to what decides on a node from outside the
// loop: the journal, the project and its node flow.
func person(db *store.DB, gen *ids.Generator, clk clock.Clock, project *config.Project) (*Supervisor, error) {
	flow, err := nodeFlow(project)
	if err != nil {
		return nil, err
	}
	s := journal(db, gen, clk)
	s.cfg.Project, s.flow = project, flow
	return s, nil
}

// BranchOfIssue is the branch of the node of an issue, read from the journal.
func BranchOfIssue(ctx context.Context, db *store.DB, project *config.Project, issue string) (string, error) {
	snap, err := db.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	n, err := snap.NodeByIssue(issue)
	if err != nil {
		return "", err
	}
	return NodeBranch(project, n), nil
}

// DecideNode applies the decision of a person on the node of an issue
// (kluzo node retry, unblock, cancel), in one transaction with the moves,
// their labels and comments, and the work it queues. A node is cancelled only
// when every node that depends on it is cancelled already.
func DecideNode(ctx context.Context, db *store.DB, gen *ids.Generator, clk clock.Clock, project *config.Project, issue string, in core.Input) error {
	s, err := person(db, gen, clk, project)
	if err != nil {
		return err
	}
	snap, err := db.Snapshot(ctx)
	if err != nil {
		return err
	}
	n, err := snap.NodeByIssue(issue)
	if err != nil {
		return err
	}
	var extra []store.Event
	if c, ok := in.(core.Cancel); ok {
		if active := activeDependents(snap, n.ID); len(active) > 0 {
			return fmt.Errorf("%w: cancel first the nodes that depend on #%s: #%s", core.ErrInvalidTransition, issue, strings.Join(active, ", #"))
		}
		// The proposal the node was blocked for goes with it.
		if extra, err = rejectPending(ctx, db, n.ID, c.By); err != nil {
			return err
		}
		c.Before = n.BlockedDetail // why it had stopped, kept with the cancel
		in = c
	}
	_, retry := in.(core.Retry)
	return s.decideRetrying(ctx, n, in, nil, retry, extra...)
}

// rejectPending are the proposal.decided that reject the pending proposals of
// a node.
func rejectPending(ctx context.Context, db *store.DB, node, by string) ([]store.Event, error) {
	ps, err := db.Proposals(ctx)
	if err != nil {
		return nil, err
	}
	var out []store.Event
	for _, p := range ps {
		if p.Node == node && p.State == contracts.ProposalPending {
			out = append(out, decided(p, contracts.ProposalRejected, by))
		}
	}
	return out, nil
}

// decided is the proposal.decided of a proposal.
func decided(p store.ProposalRow, state, by string) store.Event {
	body, _ := json.Marshal(contracts.ProposalDecided{ProposalID: p.ID, Kind: p.Kind, State: state, By: by}) // plain data
	return store.Event{Kind: contracts.EventProposalDecided, Payload: body}
}

// slotFree refuses to leave the node in state to while another node holds
// what it needs: a work slot (fewer than max nodes with core.HoldsSlot, the
// same definition as the dispatch) to run, review or gate, or the merge queue
// (core.HoldsMergeQueue, one node at a time) to integrate; and, to take the
// slot, no area in conflict with a node that takes areas (core.TakesArea; a
// blocked node releases them, ADR 0028, D5), so a node that comes back waits
// for the areas like one in the queue and never passes the nodes in work. It
// checks the dispatch of the loop and the retry of a person. It runs in the
// transaction of the decision, so a dispatch of the loop cannot slip in.
func slotFree(nodes []store.NodeSlot, node string, to core.NodeState, max int) error {
	holds, limit := core.HoldsSlot, max
	switch to {
	case core.NodeRunning, core.NodeInReview, core.NodeGating:
	case core.NodeIntegrating:
		holds, limit = core.HoldsMergeQueue, 1
	default:
		return nil
	}
	var areas []string
	for _, o := range nodes {
		if o.ID == node {
			areas = o.Areas
		}
	}
	held := 0
	for _, o := range nodes {
		if o.ID != node && holds(o.State) {
			if held++; held >= limit {
				return fmt.Errorf("%w: #%s is %s; try again when it leaves", core.ErrInvalidTransition, o.Issue, o.State)
			}
		}
	}
	for _, o := range nodes {
		if o.ID != node && core.TakesArea(o.State) && core.ShareArea(areas, o.Areas) {
			return fmt.Errorf("%w: #%s is %s and shares an area; try again when it leaves", core.ErrInvalidTransition, o.Issue, o.State)
		}
	}
	return nil
}

// activeDependents are the issues of the nodes that depend on the node and
// are not final (integrated, failed or cancelled).
func activeDependents(snap store.Snapshot, node string) []string {
	var out []string
	for _, e := range snap.Edges {
		if e.From != node {
			continue
		}
		if d, err := snap.Node(e.To); err == nil && !d.State.Final() && !slices.Contains(out, d.IssueRef) {
			out = append(out, d.IssueRef)
		}
	}
	return out
}

// DecideProposal records the decision of a person on a pending proposal
// (kluzo proposal approve|reject): proposal.decided, and the decision of the
// node blocked for it, in one transaction. An approved change becomes an
// exception of the check for its node, by path and content.
func DecideProposal(ctx context.Context, db *store.DB, gen *ids.Generator, clk clock.Clock, project *config.Project, id string, approved bool, by string) error {
	s, err := person(db, gen, clk, project)
	if err != nil {
		return err
	}
	ps, err := db.Proposals(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ps, func(p store.ProposalRow) bool { return p.ID == id })
	switch {
	case i < 0:
		return fmt.Errorf("%w: proposal %s", store.ErrNotFound, id)
	case ps[i].State != contracts.ProposalPending:
		return fmt.Errorf("%w: proposal %s is %s already", core.ErrInvalidTransition, id, ps[i].State)
	case ps[i].Kind != contracts.ProposalChange:
		return fmt.Errorf("proposals of kind %s are not decided in v0.1", ps[i].Kind)
	}
	p := ps[i]
	var body core.ChangeProposal
	if err := json.Unmarshal(p.Payload, &body); err != nil {
		return fmt.Errorf("proposal %s: %w", id, err)
	}
	snap, err := db.Snapshot(ctx)
	if err != nil {
		return err
	}
	if !snap.Workspace.State.Active() {
		return fmt.Errorf("%w: the workspace is %s", core.ErrInvalidTransition, snap.Workspace.State)
	}
	n, err := snap.Node(p.Node)
	if err != nil {
		return err
	}
	state := contracts.ProposalRejected
	if approved {
		state = contracts.ProposalApproved
	}
	return s.decideRetrying(ctx, n, core.ProposalDecided{Approved: approved, By: by, Changes: body.Changes}, nil, false, decided(p, state, by))
}
