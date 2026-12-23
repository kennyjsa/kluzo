package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/mcp"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/prompt"
	"github.com/kennyjsa/kluzo/internal/store"
)

// changes answers kluzo_changes for node n, whose worktree was created at
// since: the nodes integrated into the milestone after that commit, read when
// the agent asks, and the nodes running now in the same areas. It is nil when
// the role does not declare the tool.
func (s *Supervisor) changes(n store.NodeRow, role *config.Role, since string) mcp.ChangesFn {
	if !slices.Contains(role.MCP, mcp.ToolChanges) {
		return nil
	}
	return func(ctx context.Context) (mcp.Changes, error) {
		tip, err := s.d.Git.Head(ctx, s.cfg.Repo, s.cfg.Branch)
		if err != nil {
			return mcp.Changes{}, err
		}
		snap, err := s.d.DB.Snapshot(ctx)
		if err != nil {
			return mcp.Changes{}, err
		}
		out := mcp.Changes{Since: since, Tip: tip}
		var symbols []ports.Symbol
		if m := s.codeMapper(); m != nil {
			// The index is optional context: when it fails the symbols stay empty.
			if symbols, err = m.Find(ctx, ports.FindQuery{}); err != nil {
				s.d.Log.Warn("symbols of kluzo_changes unavailable", "workspace", s.cfg.Workspace, "err", err)
			}
		}
		for _, o := range snap.Nodes {
			if o.ID == n.ID || o.State != core.NodeIntegrated || o.MergedSHA == "" || s.d.Git.Contains(ctx, s.cfg.Repo, since, o.MergedSHA) {
				continue
			}
			in, err := s.integrated(ctx, o, symbols)
			if err != nil {
				return mcp.Changes{}, err
			}
			out.Integrated = append(out.Integrated, in)
		}
		out.ActiveInMyAreas = activeIn(n, snap.Nodes)
		return out, nil
	}
}

// working are the states of a node that has a session or a branch in motion.
var working = map[core.NodeState]bool{core.NodeRunning: true, core.NodeInReview: true, core.NodeGating: true, core.NodeQueued: true, core.NodeIntegrating: true}

// integrated describes a node merged into the milestone: the files of its
// merge, its symbols in the index and the summary of its last node-result.
func (s *Supervisor) integrated(ctx context.Context, o store.NodeRow, symbols []ports.Symbol) (mcp.Integrated, error) {
	in := mcp.Integrated{Issue: o.IssueRef, Title: prompt.Sanitize(o.Title)}
	diff, err := s.d.Git.Diff(ctx, s.cfg.Repo, o.MergedSHA+"^1", o.MergedSHA)
	if err != nil {
		return in, err
	}
	for _, f := range diff {
		in.Files = append(in.Files, f.Path)
	}
	for _, sym := range symbols {
		if slices.Contains(in.Files, sym.Path) {
			in.Symbols = append(in.Symbols, sym.Symbol)
		}
	}
	var run core.Run
	var res core.NodeResult
	if len(o.Flow) > 0 {
		if err := json.Unmarshal(o.Flow, &run); err != nil {
			return in, fmt.Errorf("node.flow of #%s: %w", o.IssueRef, err)
		}
	}
	if len(run.Report) > 0 {
		_ = json.Unmarshal(run.Report, &res) // validated by the schema when accepted
	}
	in.Summary = mcp.Wrap("node-result:"+o.IssueRef, res.Summary)
	return in, nil
}

// activeIn are the nodes at work, other than n, that share areas with it.
func activeIn(n store.NodeRow, nodes []store.NodeRow) []mcp.Active {
	var out []mcp.Active
	for _, o := range nodes {
		if o.ID == n.ID || !working[o.State] {
			continue
		}
		var shared []string
		for _, a := range n.Areas {
			if slices.Contains(o.Areas, a) {
				shared = append(shared, a)
			}
		}
		if len(shared) > 0 {
			out = append(out, mcp.Active{Issue: o.IssueRef, State: string(o.State), Areas: shared})
		}
	}
	return out
}
