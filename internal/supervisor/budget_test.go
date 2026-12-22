package supervisor_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/store"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// Each scripted session costs US$ 0.01; the milestone has US$ 60 by default.
const sessionCost = 10_000

// spend adds the cost of an earlier session to the milestone, so the next
// session ends at the budget.
func (e *env) spend(micros int64) {
	e.t.Helper()
	id, _ := ids.NewGenerator(rand.Reader).New(ids.Event, epoch)
	body, _ := json.Marshal(contracts.SessionFinished{State: "finished", CostUSDMicros: micros})
	if err := e.db.Tx(context.Background(), func(x *store.Tx) error {
		_, err := x.Append(store.Event{Header: store.Header{ID: id, TS: epoch}, Kind: contracts.EventSessionFinished, SessionID: "ss_earlier", Payload: body})
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) workspace() store.WorkspaceRow {
	e.t.Helper()
	snap, err := e.db.Snapshot(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return *snap.Workspace
}

// resume resumes the workspace as kluzo resume does.
func (e *env) resume(budget int64) error {
	return supervisor.ResumeWorkspace(context.Background(), e.db, ids.NewGenerator(rand.Reader), e.clock, supervisor.Resumption{BudgetUSDMicros: budget, By: "kenny"})
}

// AC1, AC2, AC5: the session that brings the cost to the budget pauses the
// workspace with the reason budget, journaling the event and the
// notification; the session still in flight finishes, and nothing new starts
// (no review round) until the resume with a larger budget.
func TestBudgetPausesTheMilestoneAndLetsSessionsInFlightFinish(t *testing.T) {
	e := newEnvWith(t, envOpts{prepare: func(repo string) { maxParallel(t, repo, "2") }})
	hold := make(chan struct{})
	e.held(hold)
	second := e.addNode("Settings", "ui")
	e.spend(60_000_000 - sessionCost)

	e.stepUntil("two sessions at once", func() bool { _, active := e.runtime.Peak(); return active == 2 }, nil)
	hold <- struct{}{} // one session ends and brings the cost to the budget
	e.stepUntil("the pause", func() bool { return e.workspace().State == core.WorkspacePaused }, nil)

	w := e.workspace()
	if w.PauseReason != core.PauseBudget || w.CostUSDMicros != 60_000_000 {
		t.Fatalf("workspace %s (%q), cost %d", w.State, w.PauseReason, w.CostUSDMicros)
	}
	evs := e.events(contracts.EventBudgetExhausted)
	if len(evs) != 1 {
		t.Fatalf("budget.exhausted = %d", len(evs))
	}
	var ex contracts.BudgetExhausted
	_ = json.Unmarshal(evs[0].Payload, &ex)
	if ex.SpentUSDMicros != 60_000_000 || ex.LimitUSDMicros != 60_000_000 || len(ex.Stopped) != 2 {
		t.Errorf("budget.exhausted = %+v", ex)
	}
	for range 40 { // delivers the notification; the other session is still held
		if _, err := e.sup.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	found := false
	for _, n := range e.notifier.Sent() {
		found = found || strings.Contains(n.Title, "milestone budget") && strings.Contains(n.Body, "US$ 60.00 of its budget of US$ 60.00") && strings.Contains(n.Body, "#")
	}
	if !found {
		t.Errorf("notifications = %+v", e.notifier.Sent())
	}
	if _, active := e.runtime.Peak(); active != 1 {
		t.Fatalf("%d session(s) in flight after the pause, want the other one", active)
	}

	hold <- struct{}{} // the session in flight finishes normally
	e.stepUntil("both implementers done", func() bool {
		return e.nodeState(e.node) == core.NodeInReview && e.nodeState(second) == core.NodeInReview
	}, nil)
	e.drain()
	if snap, _ := e.db.Snapshot(context.Background()); len(snap.Sessions) != 2 {
		t.Errorf("sessions = %d: a review round started under the pause", len(snap.Sessions))
	}
	if e.workspace().State != core.WorkspacePaused {
		t.Errorf("workspace %s", e.workspace().State)
	}

	close(hold)
	if err := e.resume(70_000_000); err != nil {
		t.Fatal(err)
	}
	e.drain()
	if a, b := e.nodeState(e.node), e.nodeState(second); a != core.NodeIntegrated || b != core.NodeIntegrated {
		t.Errorf("after the resume: %s and %s", a, b)
	}
}

// AC1, AC5: the gates and the integration of a node already reviewed go on in
// a workspace paused for its budget; AC5: a crash during the pause does not
// lose it, and the resume with a larger budget closes the milestone.
func TestBudgetPauseKeepsGatesAndIntegrationAndSurvivesACrash(t *testing.T) {
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	e.spend(60_000_000 - 2*sessionCost) // the reviewer's session reaches the budget

	e.stepUntil("the pause", func() bool { return e.workspace().State == core.WorkspacePaused }, nil)
	if n := e.nodeState(e.node); n == core.NodeIntegrated {
		t.Fatalf("node %s: the pause came after the integration", n)
	}
	// A crash: the supervisor is gone, and the projections come from the journal again.
	if err := e.db.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.sup = rebuild(t, e, e.tracker)
	if w := e.workspace(); w.State != core.WorkspacePaused || w.PauseReason != core.PauseBudget {
		t.Fatalf("after the crash: %s (%q)", w.State, w.PauseReason)
	}

	e.drain()
	if n := e.nodeState(e.node); n != core.NodeIntegrated {
		t.Errorf("node %s: the gates and the integration did not go on", n)
	}
	if w := e.workspace(); w.State != core.WorkspacePaused {
		t.Errorf("workspace %s: it does not close while paused", w.State)
	}
	if err := e.resume(70_000_000); err != nil {
		t.Fatal(err)
	}
	e.drain()
	if w := e.workspace(); w.State != core.WorkspaceReadyToMerge || w.PauseReason != "" || w.BudgetUSDMicros != 70_000_000 {
		t.Errorf("after the resume: %s (%q), budget %d", w.State, w.PauseReason, w.BudgetUSDMicros)
	}
	raised := e.events(contracts.EventBudgetRaised)
	if len(raised) != 1 {
		t.Fatalf("budget.raised = %d", len(raised))
	}
	var r contracts.BudgetRaised
	_ = json.Unmarshal(raised[0].Payload, &r)
	if r != (contracts.BudgetRaised{FromUSDMicros: 0, USDMicros: 70_000_000, By: "kenny"}) {
		t.Errorf("budget.raised = %+v", r)
	}
}

// AC3, AC5: a workspace paused for its budget does not resume without a new
// budget, nor with one that does not pass the spent; the refusal writes nothing.
func TestResumeAfterTheBudgetNeedsAHigherBudget(t *testing.T) {
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	e.spend(60_000_000 - sessionCost)
	e.stepUntil("the pause", func() bool { return e.workspace().State == core.WorkspacePaused }, nil)
	// Let the work that the pause left running finish before the test ends:
	// otherwise it can still be writing to the repository when t.TempDir is
	// removed, and the cleanup fails with "directory not empty".
	e.drain()
	before := len(e.events(contracts.EventWorkspaceTransition))

	if err := e.resume(0); err == nil || !strings.Contains(err.Error(), "--budget") {
		t.Errorf("resume without a budget: %v", err)
	}
	if err := e.resume(60_000_000); err == nil || !strings.Contains(err.Error(), "exceed") {
		t.Errorf("resume with a budget that does not pass the spent: %v", err)
	}
	if w := e.workspace(); w.State != core.WorkspacePaused || len(e.events(contracts.EventWorkspaceTransition)) != before || len(e.events(contracts.EventBudgetRaised)) != 0 {
		t.Errorf("a refused resume changed the workspace: %s", w.State)
	}
}
