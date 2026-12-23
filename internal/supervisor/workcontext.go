package supervisor

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/mcp"
	"github.com/kennyjsa/kluzo/internal/prompt"
	"github.com/kennyjsa/kluzo/internal/store"
)

// workContext is what kluzo_context answers for a session of node n: the
// task the prompt carries, the neighbors from the graph, and the budget left
// when the session started. It is nil when the role does not declare the
// tool, so the snapshot is read only when someone can ask for it.
func (s *Supervisor) workContext(ctx context.Context, n store.NodeRow, role *config.Role, t prompt.Task, left int64) (*mcp.WorkContext, error) {
	if !slices.Contains(role.MCP, mcp.ToolContext) {
		return nil, nil
	}
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	issue := "issue:" + n.IssueRef
	wc := &mcp.WorkContext{
		Workspace: mcp.WorkspaceInfo{Milestone: s.cfg.Milestone, Branch: s.cfg.Branch},
		Node: mcp.NodeInfo{Issue: n.IssueRef, Title: mcp.Wrap(issue, t.IssueTitle), Body: mcp.Wrap(issue, t.IssueBody),
			Areas: n.Areas, Attempt: n.Attempt, Round: n.Round},
		Budget: mcp.BudgetInfo{RemainingUSDMicros: left, RemainingMinutes: role.Budget.Minutes},
	}
	events, err := s.d.DB.Events(ctx, 0, 0)
	if err != nil {
		return nil, err
	}
	decisions, err := store.Decisions(events)
	if err != nil {
		return nil, err
	}
	for _, d := range decisions {
		from, err := snap.Node(d.NodeID)
		if err != nil {
			return nil, err
		}
		source := "decision:" + from.IssueRef
		wc.Decisions = append(wc.Decisions, mcp.DecisionInfo{Issue: from.IssueRef, Role: d.Role, Title: mcp.Wrap(source, d.Title), Rationale: mcp.Wrap(source, d.Rationale)})
	}
	for _, c := range t.Criteria {
		wc.Node.Acceptance = append(wc.Node.Acceptance, mcp.Wrap("plan:"+n.IssueRef, c.ID+": "+c.Text))
	}
	for _, e := range snap.Edges {
		kind := contracts.EdgeKind(e.Kind)
		if kind == contracts.EdgeConflict || (e.To != n.ID && e.From != n.ID) {
			continue
		}
		other, err := snap.Node(map[bool]string{true: e.From, false: e.To}[e.To == n.ID])
		if err != nil {
			return nil, err
		}
		nb := mcp.Neighbor{Issue: other.IssueRef, State: string(other.State), Title: mcp.Wrap("issue:"+other.IssueRef, other.Title)}
		switch {
		case e.From == n.ID:
			wc.Neighbors.Dependents = append(wc.Neighbors.Dependents, nb)
		case kind == contracts.EdgeContract:
			wc.Neighbors.Contracts = append(wc.Neighbors.Contracts, nb)
		default:
			wc.Neighbors.BlockedBy = append(wc.Neighbors.BlockedBy, nb)
		}
	}
	if w := t.Why; w != nil {
		if w.Review != nil {
			for _, f := range w.Review.Findings {
				wc.Previous.ReviewFindings = append(wc.Previous.ReviewFindings,
					mcp.Wrap("finding:"+f.ID, fmt.Sprintf("%s %s:%s %s", f.ID, f.File, strconv.Itoa(f.Line), f.Message)))
			}
		}
		for _, g := range w.Gate {
			wc.Previous.GateFailures = append(wc.Previous.GateFailures, mcp.Wrap("gate:"+g.Name, fmt.Sprintf("%s exit %d\n%s", g.Name, g.ExitCode, g.Log)))
		}
		if w.Triage != nil {
			note := mcp.Wrap("triage:"+n.IssueRef, w.Triage.Summary)
			wc.Previous.TriageNote = &note
		}
	}
	return wc, nil
}
