package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// kluzo proposal list|approve|reject and kluzo node retry|unblock|cancel find
// the workspace by the proposal id or the issue, among those of the project.
func TestProposalAndNodeCommands(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	proposeFor(t, e, []core.ProposalChange{{Path: "a_test.go", Reason: "a_test.go is a test file and was deleted"}})
	// Who decides is an operator, never $USER (plan.md).
	if err := (DecideProposal{Host: e.host}).Execute(ctx, DecideProposalInput{ConfigDir: e.dir, ID: "pp_1"}); !errors.Is(err, ErrNotOperator) {
		t.Errorf("proposal decided without operators: %v", err)
	}
	for _, a := range []NodeAction{NodeRetry, NodeUnblock, NodeCancel} {
		if _, err := (DecideNode{Host: e.host}).Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: "1", Action: a}); !errors.Is(err, ErrNotOperator) {
			t.Errorf("node %s without operators: %v", a, err)
		}
	}
	e.operators(t, "kenny")
	if err := (DecideProposal{Host: e.host}).Execute(ctx, DecideProposalInput{ConfigDir: e.dir, ID: "pp_1", By: "intruder"}); !errors.Is(err, ErrNotOperator) {
		t.Errorf("proposal decided by who is not an operator: %v", err)
	}

	items, err := ListProposals{Host: e.host}.Execute(ctx, e.dir)
	if err != nil || len(items) != 1 || items[0].ID != "pp_1" || items[0].Issue != "1" || items[0].Milestone != "v0.1" || items[0].State != "pending" ||
		len(items[0].Changes) != 1 || !strings.Contains(items[0].Changes[0], "deleted") {
		t.Fatalf("list = %+v, %v", items, err)
	}
	node1 := func(a NodeAction) error {
		_, err := DecideNode{Host: e.host}.Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: "1", Action: a})
		return err
	}
	if err := node1(NodeUnblock); !errors.Is(err, ErrRefused) {
		t.Errorf("unblock of a node blocked for a proposal: %v", err)
	}
	if err := (DecideProposal{Host: e.host}).Execute(ctx, DecideProposalInput{ConfigDir: e.dir, ID: "pp_9", Approve: true}); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("unknown proposal: %v", err)
	}
	if err := (DecideProposal{Host: e.host}).Execute(ctx, DecideProposalInput{ConfigDir: e.dir, ID: "pp_1"}); err != nil {
		t.Fatal(err)
	}
	items, _ = ListProposals{Host: e.host}.Execute(ctx, e.dir)
	if len(items) != 1 || items[0].State != "rejected" || items[0].DecidedBy != "kenny" {
		t.Errorf("after the rejection: %+v", items)
	}
	if err := node1(NodeRetry); !errors.Is(err, ErrRefused) {
		t.Errorf("retry of a running node: %v", err)
	}
	if err := node1(NodeCancel); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "#2") {
		t.Errorf("cancel of a node #2 depends on: %v", err)
	}
	if _, err := (DecideNode{Host: e.host}).Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: "2", Action: NodeCancel}); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "#3") {
		t.Errorf("cancel of a node #3 depends on: %v", err)
	}
	for _, issue := range []string{"3", "2"} {
		if _, err := (DecideNode{Host: e.host}).Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: issue, Action: NodeCancel}); err != nil {
			t.Fatalf("cancel #%s: %v", issue, err)
		}
	}
	if _, err := (DecideNode{Host: e.host}).Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: "77", Action: NodeRetry}); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("unknown issue: %v", err)
	}
	st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, n := range st.Nodes {
		states[n.Issue] = n.State
	}
	if states["1"] != "running" || states["2"] != "cancelled" || states["3"] != "cancelled" {
		t.Errorf("states %v", states)
	}
}

// proposeFor blocks node #1 of the planned workspace for the proposal pp_1
// with the changes, as the check after its round would.
func proposeFor(t *testing.T, e workspaceEnv, changes []core.ProposalChange) {
	t.Helper()
	ctx := context.Background()
	h := e.host.fill()
	o, err := open(ctx, h, e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	// Node #1 dispatched, and blocked for a proposal by the check after its round.
	var node string
	for _, n := range o.snap.Nodes {
		if n.IssueRef == "1" {
			node = n.ID
		}
	}
	hdr := func() store.Header {
		id, _ := h.IDs.New(ids.Event, h.Clock.Now())
		return store.Header{ID: id, TS: h.Clock.Now()}
	}
	lim := core.Limits{MaxAttempts: 3}
	payload, _ := json.Marshal(map[string]any{"changes": changes})
	created, _ := json.Marshal(contracts.ProposalCreated{ProposalID: "pp_1", Kind: contracts.ProposalChange, State: contracts.ProposalPending, Blocking: true, Payload: payload})
	if err := o.db.Tx(ctx, func(x *store.Tx) error {
		for _, ev := range []core.NodeEvent{{Trigger: core.TriggerDepsSatisfied}, {Trigger: core.TriggerDispatched}, {Trigger: core.TriggerBlock, Reason: core.BlockedProposal}} {
			if _, err := x.TransitionNode(node, ev, lim, "", hdr()); err != nil {
				return err
			}
		}
		_, err := x.Append(store.Event{Header: hdr(), Kind: contracts.EventProposalCreated, NodeID: node, Payload: created})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = o.db.Close()
}

// A workspace whose journal an older binary wrote is still found by kluzo
// node: its journal is migrated, as kluzo run would.
func TestNodeCommandOnAnOlderJournal(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	out, err := PlanWorkspace{Host: e.host}.Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(out.Dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE proposals`, `ALTER TABLE nodes DROP COLUMN blocked_detail`, `ALTER TABLE workspace DROP COLUMN milestone_ref`, `ALTER TABLE workspace DROP COLUMN pause_reason`, `ALTER TABLE sessions DROP COLUMN input_tokens`, `ALTER TABLE sessions DROP COLUMN output_tokens`, `ALTER TABLE sessions DROP COLUMN cache_read_tokens`, `ALTER TABLE sessions DROP COLUMN cache_creation_tokens`, `ALTER TABLE sessions DROP COLUMN turns`, `DELETE FROM schema_migrations WHERE version >= 5`} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()
	e.operators(t, "kenny")
	if _, err := (DecideNode{Host: e.host}).Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: "3", Action: NodeCancel}); err != nil {
		t.Fatalf("cancel on an older journal: %v", err)
	}
	items, err := ListProposals{Host: e.host}.Execute(ctx, e.dir)
	if err != nil || len(items) != 0 {
		t.Errorf("proposals after the migration: %+v %v", items, err)
	}
}

// kluzo node cancel takes a failed node out of the milestone
// (state-machine.md): the only way it leaves.
func TestNodeCancelOfAFailedNode(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	e.operators(t, "kenny")
	h := e.host.fill()
	o, err := open(ctx, h, e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	// Node #3 depends on nothing after it: no dependent stops its cancel.
	var node string
	for _, n := range o.snap.Nodes {
		if n.IssueRef == "3" {
			node = n.ID
		}
	}
	if err := o.db.Tx(ctx, func(x *store.Tx) error {
		id, _ := h.IDs.New(ids.Event, h.Clock.Now())
		_, err := x.TransitionNode(node, core.NodeEvent{Trigger: core.TriggerFail}, core.Limits{MaxAttempts: 3}, "refs/heads/main moved", store.Header{ID: id, TS: h.Clock.Now()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = o.db.Close()
	// kluzo status says why the node failed (blocked_detail in --json).
	detail := func(want string) {
		t.Helper()
		st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range st.Nodes {
			if n.Issue != "3" {
				continue
			}
			raw, _ := json.Marshal(n)
			var got map[string]any
			_ = json.Unmarshal(raw, &got)
			if got["blocked_detail"] != want {
				t.Errorf("node #3 in status --json: %s, want blocked_detail %q", raw, want)
			}
		}
	}
	detail("refs/heads/main moved")
	if _, err := (DecideNode{Host: e.host}).Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: "3", Action: NodeCancel}); err != nil {
		t.Fatalf("cancel of a failed node: %v", err)
	}
	for _, a := range []NodeAction{NodeRetry, NodeUnblock, NodeCancel} {
		if _, err := (DecideNode{Host: e.host}).Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: "3", Action: a}); !errors.Is(err, ErrRefused) {
			t.Errorf("%s of a cancelled node: %v", a, err)
		}
	}
	st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range st.Nodes {
		if n.Issue == "3" && n.State != "cancelled" {
			t.Errorf("node #3 is %s", n.State)
		}
	}
	detail("cancelled by kenny; it was failed: refs/heads/main moved")
}

// kluzo proposal show gives the rule, the place and the lines around it at
// the head of the node; once the worktree is gone it says so.
func TestShowProposal(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	out, err := PlanWorkspace{Host: e.host}.Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	proposeFor(t, e, []core.ProposalChange{
		{Path: "pkg/a.go", Rule: "lint.suppression", Line: 4, Reason: "a lint suppression was added"},
		{Path: "gone.go", Rule: "test.deleted", Reason: "gone.go was deleted"},
	})
	tree := filepath.Join(out.Dir, "worktrees", "1")
	if err := os.MkdirAll(filepath.Join(tree, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "pkg", "a.go"), []byte("l1\nl2\nl3\nl4\nl5\nl6\nl7\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := ShowProposal{Host: e.host}.Execute(ctx, e.dir, "pp_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Milestone != "v0.1" || got.Issue != "1" || got.State != "pending" || got.WorktreeCleaned || len(got.Changes) != 2 {
		t.Fatalf("shown = %+v", got)
	}
	if c := got.Changes[0]; c.Rule != "lint.suppression" || c.At != "pkg/a.go:4" || !slices.Equal(c.Snippet, []string{"2: l2", "3: l3", "4: l4", "5: l5", "6: l6"}) {
		t.Errorf("first change = %+v", c)
	}
	if c := got.Changes[1]; c.At != "gone.go" || c.Snippet != nil {
		t.Errorf("a change with no line = %+v", c)
	}
	items, err := ListProposals{Host: e.host}.Execute(ctx, e.dir)
	if err != nil || len(items) != 1 || items[0].Rule != "lint.suppression" || items[0].At != "pkg/a.go:4" {
		t.Errorf("list = %+v, %v", items, err)
	}

	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	got, err = ShowProposal{Host: e.host}.Execute(ctx, e.dir, "pp_1")
	if err != nil || !got.WorktreeCleaned || got.Changes[0].Snippet != nil {
		t.Errorf("without the worktree: %+v, %v", got, err)
	}
	if _, err := (ShowProposal{Host: e.host}).Execute(ctx, e.dir, "pp_9"); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("unknown proposal: %v", err)
	}
}

// A proposal an older binary recorded has no rule and no line: it still opens.
func TestShowProposalOfAnOlderJournal(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	proposeFor(t, e, nil)
	raw := []byte(`{"changes":[{"path":"a_test.go","reason":"deleted","sha256":""}]}`)
	var body core.ChangeProposal
	if err := json.Unmarshal(raw, &body); err != nil || body.Changes[0].Rule != "" || body.Changes[0].Line != 0 {
		t.Fatalf("old payload: %+v, %v", body, err)
	}
	if out, _ := json.Marshal(body.Changes[0]); strings.Contains(string(out), "rule") || strings.Contains(string(out), "line") {
		t.Errorf("empty rule and line are written: %s", out)
	}
	got, err := ShowProposal{Host: e.host}.Execute(ctx, e.dir, "pp_1")
	if err != nil || got.Issue != "1" {
		t.Errorf("show with no changes: %+v, %v", got, err)
	}
}

// kluzo status without a milestone lists the workspaces of the project.
func TestListWorkspaces(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	items, err := ListWorkspaces{Host: e.host}.Execute(ctx, e.dir)
	if err != nil || len(items) != 0 {
		t.Fatalf("before a plan: %+v, %v", items, err)
	}
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	items, err = ListWorkspaces{Host: e.host}.Execute(ctx, e.dir)
	if err != nil || len(items) != 1 || items[0].Milestone != "v0.1" || items[0].State == "" || len(items[0].Nodes) == 0 {
		t.Errorf("workspaces = %+v, %v", items, err)
	}
}

// AC1 of kluzo_propose_node: a pending proposal of any kind is in
// kluzo proposal list and in kluzo status, until it is decided.
func TestPendingProposalsAreInListAndStatus(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil || st.Proposals == nil || len(st.Proposals) != 0 {
		t.Fatalf("status without proposals: %+v, %v", st.Proposals, err)
	}
	proposeFor(t, e, []core.ProposalChange{{Path: "a_test.go", Reason: "a test was deleted"}})
	h := e.host.fill()
	o, err := open(ctx, h, e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	node := o.snap.Nodes[0].ID
	for _, n := range o.snap.Nodes {
		if n.IssueRef == "1" {
			node = n.ID
		}
	}
	id, _ := h.IDs.New(ids.Event, h.Clock.Now())
	created, _ := json.Marshal(contracts.ProposalCreated{ProposalID: "pp_2", Kind: "new_node", State: contracts.ProposalPending, Payload: json.RawMessage(`{"kind":"new_node","title":"t","why":"w"}`)})
	if err := o.db.Tx(ctx, func(x *store.Tx) error {
		_, err := x.Append(store.Event{Header: store.Header{ID: id, TS: h.Clock.Now()}, Kind: contracts.EventProposalCreated, NodeID: node, Payload: created})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = o.db.Close()

	st, err = Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil || len(st.Proposals) != 2 {
		t.Fatalf("status proposals = %+v, %v", st.Proposals, err)
	}
	want := []StatusProposal{{ID: "pp_1", Kind: contracts.ProposalChange, Issue: "1", Blocking: true}, {ID: "pp_2", Kind: "new_node", Issue: "1"}}
	if !slices.Equal(st.Proposals, want) {
		t.Errorf("status proposals = %+v, want %+v", st.Proposals, want)
	}
	items, err := ListProposals{Host: e.host}.Execute(ctx, e.dir)
	if err != nil || len(items) != 2 || items[1].ID != "pp_2" || items[1].Kind != "new_node" || items[1].State != "pending" {
		t.Errorf("list = %+v, %v", items, err)
	}
}

// AC1: kluzo answer finds the workspace by the question id, takes who answers
// from tracker.operators, records question.answered and takes the node out of
// blocked (question).
func TestAnswerCommand(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	h := e.host.fill()
	o, err := open(ctx, h, e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	var node string
	for _, n := range o.snap.Nodes {
		if n.IssueRef == "1" {
			node = n.ID
		}
	}
	hdr := func() store.Header {
		id, _ := h.IDs.New(ids.Event, h.Clock.Now())
		return store.Header{ID: id, TS: h.Clock.Now()}
	}
	asked, _ := json.Marshal(contracts.QuestionAsked{QuestionID: "qs_1", Blocking: true, Question: "Which scope?", Why: "Undefined."})
	if err := o.db.Tx(ctx, func(x *store.Tx) error {
		for _, ev := range []core.NodeEvent{{Trigger: core.TriggerDepsSatisfied}, {Trigger: core.TriggerDispatched}, {Trigger: core.TriggerBlock, Reason: core.BlockedQuestion}} {
			if _, err := x.TransitionNode(node, ev, core.Limits{MaxAttempts: 3}, "", hdr()); err != nil {
				return err
			}
		}
		_, err := x.Append(store.Event{Header: hdr(), Kind: contracts.EventQuestionAsked, NodeID: node, Payload: asked})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = o.db.Close()

	answer := func(id, text, by string) error {
		return AnswerQuestion{Host: e.host}.Execute(ctx, AnswerQuestionInput{ConfigDir: e.dir, ID: id, Answer: text, By: by})
	}
	if err := answer("qs_1", "Same clinic.", ""); !errors.Is(err, ErrNotOperator) {
		t.Errorf("answered without operators: %v", err)
	}
	e.operators(t, "kenny")
	if err := answer("qs_1", "Same clinic.", "intruder"); !errors.Is(err, ErrNotOperator) {
		t.Errorf("answered by who is not an operator: %v", err)
	}
	if err := answer("qs_9", "Same clinic.", ""); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("unknown question: %v", err)
	}
	if err := answer("qs_1", "  ", ""); err == nil {
		t.Error("an empty answer was accepted")
	}
	if err := answer("qs_1", "Same clinic.", ""); err != nil {
		t.Fatal(err)
	}
	o, err = open(ctx, h, e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	for _, n := range o.snap.Nodes {
		if n.IssueRef == "1" && n.State != core.NodeRunning {
			t.Errorf("node #1 is %s (%s) after the answer", n.State, n.BlockedReason)
		}
	}
	events, err := o.db.Events(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	qs, err := store.Questions(events)
	if err != nil || len(qs) != 1 || qs[0].Answer == nil || qs[0].Answer.By != "kenny" || qs[0].Answer.Answer != "Same clinic." {
		t.Errorf("questions %+v, %v", qs, err)
	}
	if err := answer("qs_1", "again", ""); !errors.Is(err, ErrRefused) {
		t.Errorf("answered twice: %v", err)
	}
}

// AC1, AC2 of kluzo run --active: every workspace not closed is run, the
// ready_to_merge ones too; a workspace that fails does not stop the others.
func TestRunActive(t *testing.T) {
	for state, want := range map[core.WorkspaceState]bool{
		core.WorkspaceRunning: true, core.WorkspacePaused: true, core.WorkspaceClosing: true, core.WorkspaceReadyToMerge: true,
		core.WorkspaceApproved: true, core.WorkspaceMerged: false, core.WorkspaceArchived: false, core.WorkspaceCancelled: false,
		core.WorkspaceFailed: false, core.WorkspaceAwaitingApproval: false, core.WorkspaceRefining: false,
	} {
		if runnable(state) != want {
			t.Errorf("runnable(%s) = %v", state, !want)
		}
	}
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	called := false
	run := func(_ context.Context, _ Host, _ RunWorkspaceInput) (core.WorkspaceState, error) {
		called = true
		return core.WorkspaceMerged, nil
	}
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	got, err := RunActive{Host: e.host, Run: run}.Execute(ctx, e.dir)
	if err != nil || len(got) != 0 || called {
		t.Errorf("workspace awaiting approval: %+v, %v, called=%v", got, err, called)
	}
}

// moveTo appends a transition of the workspace of a milestone to the state
// given, as the supervisor would have left it.
func moveTo(t *testing.T, e workspaceEnv, milestone string, to core.WorkspaceState) {
	t.Helper()
	ctx := context.Background()
	p, err := project(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := place(e.host.fill().Env, p, e.dir, milestone)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, pl.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	evs, err := db.Events(ctx, 0, 1)
	if err != nil || len(evs) == 0 {
		t.Fatal(err)
	}
	snap, err := db.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hd := evs[0].Header
	hd.ID += "-to-" + string(to)
	payload := `{"from":"` + string(snap.Workspace.State) + `","to":"` + string(to) + `","reason":"test"}`
	err = db.Tx(ctx, func(x *store.Tx) error {
		_, err := x.Append(store.Event{Header: hd, Kind: contracts.EventWorkspaceTransition, Payload: []byte(payload)})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Of two workspaces to run, one ready_to_merge and one that fails, both are
// passed to Run, both results come back, and a merged one is left alone.
func TestRunActiveKeepsGoingAfterAnError(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	for _, m := range []string{"v0.1", "v0.2", "v0.3"} {
		if m != "v0.1" {
			ms := e.tracker.AddMilestone(m, "")
			issue, err := e.tracker.CreateIssue(ctx, ports.NewIssue{Title: "issue", MilestoneRef: ms}, m)
			if err != nil {
				t.Fatal(err)
			}
			plan := strings.Join([]string{"version: 1", "plan_version: 1", "milestone: " + m, "nodes:", "  - issue: " + issue.Ref, "    areas: [store]", "    acceptance: [persists]", ""}, "\n")
			if err := os.WriteFile(filepath.Join(e.dir, "plans", m+".yaml"), []byte(plan), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: m}); err != nil {
			t.Fatal(err)
		}
	}
	moveTo(t, e, "v0.1", core.WorkspaceReadyToMerge)
	moveTo(t, e, "v0.2", core.WorkspaceRunning)
	moveTo(t, e, "v0.3", core.WorkspaceMerged)
	boom := errors.New("boom")
	var mu sync.Mutex
	called := map[string]bool{}
	logs := map[string]*slog.Logger{}
	run := func(_ context.Context, h Host, in RunWorkspaceInput) (core.WorkspaceState, error) {
		mu.Lock()
		defer mu.Unlock()
		called[in.Milestone], logs[in.Milestone] = true, h.Log
		if in.Milestone == "v0.1" {
			return "", boom
		}
		return core.WorkspaceMerged, nil
	}
	got, err := RunActive{Host: e.host, Run: run}.Execute(ctx, e.dir)
	if err != nil || len(got) != 2 {
		t.Fatalf("results = %+v, %v", got, err)
	}
	if got[0].Milestone != "v0.1" || !errors.Is(got[0].Err, boom) || got[1].Milestone != "v0.2" || got[1].Err != nil || got[1].State != core.WorkspaceMerged {
		t.Errorf("results = %+v", got)
	}
	if !called["v0.1"] || !called["v0.2"] || called["v0.3"] {
		t.Errorf("run called for %v", called)
	}
	if logs["v0.1"] == nil || logs["v0.1"] == logs["v0.2"] {
		t.Error("each workspace needs its own log")
	}
}
