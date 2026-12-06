package supervisor

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
	"github.com/kennyjsa/kluzo/internal/store"
)

// The approval queues one tracker.set_dependencies per issue with an edge only
// the plan has; the effect writes every incoming edge, keeps what the tracker
// had and is idempotent; the graph loaded again has no plan-only edge (AC2, AC4).
func TestApprovalWritesThePlanOnlyEdges(t *testing.T) {
	ctx := context.Background()
	_, db, gen, clk := testJournal(t)
	tr := fakes.NewTracker(clk)
	tr.AddMilestone("v1", "")
	var refs []string
	var nodes []NewNode
	var issues []ports.Issue
	var plan []core.PlanNode
	for _, title := range []string{"A", "B", "C"} {
		is, err := tr.CreateIssue(ctx, ports.NewIssue{Title: title}, "seed-"+title)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := gen.New(ids.Node, clk.Now())
		refs = append(refs, is.Ref)
		issues = append(issues, is)
		nodes = append(nodes, NewNode{ID: id, Added: contracts.NodeAdded{IssueRef: is.Ref, Title: title, Areas: []string{"a"}}})
		plan = append(plan, core.PlanNode{Issue: is.Ref, Title: title, Areas: []string{"a"}, Acceptance: []string{"works"}})
	}
	a, b, c := refs[0], refs[1], refs[2]
	plan[1].BlocksOn = []string{a} // only in the plan
	plan[1].ContractOn = []string{c}
	if err := tr.SetDependencies(ctx, b, []ports.Dependency{{FromRef: c, ToRef: b, Kind: contracts.EdgeContract}}); err != nil {
		t.Fatal(err)
	}
	deps, _ := tr.Dependencies(ctx, b)
	g, problems, planOnly := core.GraphFromPlan(plan, issues, deps)
	if len(problems) != 0 || len(planOnly) != 1 {
		t.Fatalf("problems %v, plan-only %v", problems, planOnly)
	}
	if err := CreateWorkspace(ctx, db, gen, clk, NewWorkspace{Created: contracts.WorkspaceCreated{ID: "ws_1", Branch: "milestone/v1", BaseSHA: "x"}, Nodes: nodes, Edges: g.Edges}); err != nil {
		t.Fatal(err)
	}
	if err := ApprovePlan(ctx, db, gen, clk, PlanApproval{Approved: contracts.PlanApproved{PlanVersion: 1, By: "kenny"}, Path: "p.yaml", Content: []byte("x: 1\n"), SyncDependencies: planOnly}); err != nil {
		t.Fatal(err)
	}
	pending, err := db.PendingEffects(ctx, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 50)
	if err != nil {
		t.Fatal(err)
	}
	var sync []effectPayload
	for _, f := range pending {
		if f.Kind != string(core.EffectSetDependencies) {
			// held back, so that Step below reaches the set_dependencies effect
			if err := db.Tx(ctx, func(tx *store.Tx) error { return tx.RetryEffect(f.ID, "held", clk.Now().Add(time.Hour)) }); err != nil {
				t.Fatal(err)
			}
			continue
		}
		var p effectPayload
		if err := json.Unmarshal(f.Payload, &p); err != nil {
			t.Fatal(err)
		}
		sync = append(sync, p)
	}
	if len(sync) != 1 || sync[0].Issue != b || sync[0].Node != nodes[1].ID {
		t.Fatalf("set_dependencies effects = %+v, want one for #%s", sync, b)
	}

	s := &Supervisor{d: Deps{DB: db, Tracker: tr, Clock: clk, Log: slog.New(slog.DiscardHandler)}}
	var first []ports.Dependency
	for i := range 2 { // the second run changes nothing
		if i == 0 { // the first goes through Step, to execute and its effect case
			if busy, err := s.Step(ctx); err != nil || !busy {
				t.Fatalf("Step = %v, %v", busy, err)
			}
		} else if err := s.setDependencies(ctx, sync[0]); err != nil {
			t.Fatal(err)
		}
		got, _ := tr.Dependencies(ctx, b)
		if i == 0 {
			first = got
		} else if !slices.Equal(got, first) {
			t.Errorf("repeat changed the dependencies: %v, then %v", first, got)
		}
	}
	want := []ports.Dependency{
		{FromRef: a, ToRef: b, Kind: contracts.EdgeBlocks, Source: ports.SourceNative},
		{FromRef: c, ToRef: b, Kind: contracts.EdgeContract, Source: ports.SourceDescription},
	}
	if !slices.Equal(first, want) {
		t.Errorf("dependencies of #%s = %v, want %v", b, first, want)
	}
	_, problems, planOnly = core.GraphFromPlan(plan, issues, first)
	if len(problems) != 0 || len(planOnly) != 0 {
		t.Errorf("after the effect: problems %v, plan-only %v", problems, planOnly)
	}
}
