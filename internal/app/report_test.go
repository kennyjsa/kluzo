package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/store"
	"github.com/kennyjsa/kluzo/internal/store/storetest"
)

var updateGolden = flag.Bool("update-report-golden", false, "rewrite testdata/report.golden.json")

var reportEpoch = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

// reportJournal is a fixture journal: node n1 is sent back by the review
// (F1), fails a gate, and is blocked by a proposal; node n2 is blocked by a
// session cause, then paused; node n3 waits. Times are fixed, never read.
func reportJournal() []store.Event {
	seq := 0
	var out []store.Event
	add := func(at int, kind, node, session string, p any) {
		seq++
		b, err := json.Marshal(p)
		if err != nil {
			panic(err)
		}
		out = append(out, store.Event{Header: store.Header{ID: fmt.Sprintf("ev_%02d", seq), TS: reportEpoch.Add(time.Duration(at) * time.Second)},
			Kind: kind, NodeID: node, SessionID: session, Payload: b})
	}
	tr := func(at int, node, from, to, reason string, attempt, round int, blocked, detail string) {
		add(at, contracts.EventNodeTransition, node, "", contracts.NodeTransition{From: from, To: to, Reason: reason, Attempt: attempt, Round: round, BlockedReason: blocked, Detail: detail})
	}
	add(0, contracts.EventWorkspaceCreated, "", "", contracts.WorkspaceCreated{ID: "ws_1", Branch: "milestone/v1", BaseSHA: "abc", BudgetUSDMicros: 10_000_000, NodeTargetUSDMicros: 620_000})
	add(1, contracts.EventWorkspaceTransition, "", "", contracts.WorkspaceTransition{From: "", To: "refining", Reason: "create"})
	for i, n := range []string{"n1", "n2", "n3"} {
		add(2+i, contracts.EventNodeAdded, n, "", contracts.NodeAdded{IssueRef: string(rune('1' + i)), Title: "Node " + n, Areas: []string{"app"}})
	}
	add(10, contracts.EventPlanApproved, "", "", contracts.PlanApproved{PlanVersion: 1, By: "ana"})
	add(15, contracts.EventMilestoneSynced, "", "", contracts.MilestoneSynced{BeforeSHA: "b1b1b1b2", AfterSHA: "a2a2a2a3", MainSHA: "c3c3c3c4"})
	add(16, contracts.EventMilestoneTagged, "", "", contracts.MilestoneTagged{Tag: "v1.0.0", SHA: "d4d4d4d5"})
	add(17, contracts.EventBranchesDeleted, "", "", contracts.BranchesDeleted{Branches: []string{"issue/1-a", "milestone/v1"}})
	add(18, contracts.EventBudgetRaised, "", "", contracts.BudgetRaised{FromUSDMicros: 10_000_000, USDMicros: 20_000_000, By: "ana"})
	tr(20, "n1", "planned", "ready", "deps_satisfied", 0, 0, "", "")
	tr(30, "n1", "ready", "running", "dispatched", 1, 0, "", "")
	tr(130, "n1", "running", "in_review", "implementer_done", 1, 0, "", "")
	tr(160, "n1", "in_review", "running", "review_rejected", 1, 1, "", "0 unmet criteria and 2 open findings (F1 major at a.go:3: x; F2 minor at b.go:9: y)")
	tr(260, "n1", "running", "in_review", "implementer_done", 1, 1, "", "")
	tr(280, "n1", "in_review", "gating", "review_approved", 1, 1, "", "")
	add(281, contracts.EventGateStarted, "n1", "", contracts.GateRun{Gate: "test", SHA: "s1"})
	add(291, contracts.EventGateFinished, "n1", "", contracts.GateRun{Gate: "test", SHA: "s1", State: "failed", Findings: 2})
	// The return by the gate carries its signature; the others of the fixture
	// are from a journal before the signatures.
	add(250, contracts.EventQueueWarned, "n2", "", contracts.QueueWarned{WaitedMS: 1_860_000, Areas: []string{"app"}, Held: []string{"1"}})
	add(299, contracts.EventTriageDecided, "n1", "", contracts.TriageDecided{Rule: "gate-red", Action: contracts.TriageReturnImplementer, Cause: "gate_failed", Stage: "gate", Gate: "test", Count: 1})
	add(300, contracts.EventNodeTransition, "n1", "", contracts.NodeTransition{From: "gating", To: "running", Reason: "gate_failed", Attempt: 1, Round: 1, Detail: "gates failed: test",
		Signature: core.NewSignature("gate_failed", "gate", "test", "--- FAIL: TestX (0.12s)")})
	add(301, contracts.EventNodeTransition, "n3", "", contracts.NodeTransition{From: "gating", To: "running", Reason: "gate_failed", Attempt: 1, Round: 1, Detail: "gates failed: test",
		Signature: core.NewSignature("gate_failed", "gate", "test", "--- FAIL: TestX (9.9s)")})
	tr(400, "n1", "running", "in_review", "implementer_done", 1, 1, "", "")
	tr(420, "n1", "in_review", "gating", "review_approved", 1, 2, "", "")
	add(421, contracts.EventGateStarted, "n1", "", contracts.GateRun{Gate: "test", SHA: "s2"})
	add(441, contracts.EventGateFinished, "n1", "", contracts.GateRun{Gate: "test", SHA: "s2", State: "passed"})
	tr(450, "n1", "gating", "blocked", "block", 1, 2, "proposal", "the work needs a human decision: change of go.mod")
	tr(550, "n1", "blocked", "gating", "unblock", 1, 2, "", "")

	tr(40, "n2", "planned", "ready", "deps_satisfied", 0, 0, "", "")
	tr(50, "n2", "ready", "running", "dispatched", 1, 0, "", "")
	add(60, contracts.EventSessionFinished, "n2", "ss_1", contracts.SessionFinished{State: "failed", Cause: "auth"})
	tr(61, "n2", "running", "blocked", "block", 1, 0, "paused", "implementer session: auth")
	tr(90, "n2", "blocked", "running", "unblock", 1, 0, "", "")
	tr(100, "n2", "running", "blocked", "block", 1, 0, "paused", "paused by a person")
	manifest := func(size int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"sizes":{"protocol":%d,"role":%d,"rules":0,"task":%d}}`, size, size/2, size/4))
	}
	add(31, contracts.EventSessionStarted, "n1", "ss_a", contracts.SessionStarted{Role: "implementer", Model: "m1", Attempt: 1, Manifest: manifest(4000)})
	add(161, contracts.EventSessionStarted, "n1", "ss_a", contracts.SessionStarted{Role: "implementer", Model: "m1", Attempt: 1, Round: 1, Manifest: manifest(2000)})
	add(131, contracts.EventSessionStarted, "n1", "ss_b", contracts.SessionStarted{Role: "reviewer", Model: "m2", Attempt: 1, Manifest: manifest(1000)})
	// The turns of ss_a: the context grows, and the first turns read.
	turn := func(at int, session string, n int, in, read, write, out int64, tools ...contracts.TurnTool) {
		add(at, contracts.EventTurn, "n1", session, contracts.Turn{N: n, InputTokens: in, CacheReadTokens: read, CacheCreationTokens: write, OutputTokens: out, Tools: tools})
	}
	turn(32, "ss_a", 1, 10, 0, 5000, 20, contracts.TurnTool{Name: "Read", Bytes: 4000}, contracts.TurnTool{Name: "Grep", Bytes: 300})
	turn(33, "ss_a", 2, 5, 5000, 800, 30, contracts.TurnTool{Name: "Glob", Bytes: 100}, contracts.TurnTool{Name: "Read", Bytes: 9000})
	turn(34, "ss_a", 3, 5, 5800, 1200, 40, contracts.TurnTool{Name: "Edit", Bytes: 50}, contracts.TurnTool{Name: "Bash", Bytes: 700})
	turn(35, "ss_a", 4, 5, 7000, 100, 10)
	turn(132, "ss_b", 1, 2, 0, 900, 5, contracts.TurnTool{Name: "Read", Bytes: 600})
	// A session from before the manifest and the tokens existed.
	add(51, contracts.EventSessionStarted, "n2", "ss_old", contracts.SessionStarted{Role: "implementer", Model: "m1", Attempt: 1})
	// Decisions by both ways: n1 records one with kluzo_decision and delivers
	// it again, with another, in its result; the result of n2 repeats none.
	add(36, contracts.EventDecisionRecorded, "n1", "ss_a", contracts.DecisionRecorded{DecisionID: "dc_1", Author: "implementer", Title: "UTC in the database", Rationale: "Convert at the edge."})
	add(130, contracts.EventSessionFinished, "n1", "ss_a", contracts.SessionFinished{State: "finished", Result: json.RawMessage(
		`{"decisions":[{"title":"UTC in the database","rationale":"Convert at the edge."},{"title":"Slots of 15 minutes","rationale":"Matches the clinic."}]}`)})
	// The journal is in time order; the ids stay unique.
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS.Before(out[j].TS) })
	return out
}

// reportSnapshot is the projection the journal above leaves.
func reportSnapshot() store.Snapshot {
	return store.Snapshot{
		Workspace: &store.WorkspaceRow{ID: "ws_1", State: "running", BudgetUSDMicros: 10_000_000, CostUSDMicros: 2_500_000},
		Nodes: []store.NodeRow{
			{ID: "n1", IssueRef: "1", Title: "Node n1", State: "gating", Attempt: 1, Round: 2},
			{ID: "n2", IssueRef: "2", Title: "Node n2", State: "blocked", Attempt: 1},
			{ID: "n3", IssueRef: "3", Title: "Node n3", State: "planned"},
		},
		Sessions: []store.SessionRow{
			{ID: "ss_a", NodeID: "n1", Role: "implementer", Model: "m1", Attempt: 1, Round: 0, CostUSDMicros: 1_000_000, Tokens: contracts.Tokens{Input: 100, Output: 50, CacheRead: 800, CacheCreation: 100}, Turns: 10},
			{ID: "ss_c", NodeID: "n1", Role: "implementer", Model: "m1", Attempt: 1, Round: 1, CostUSDMicros: 500_000, Tokens: contracts.Tokens{Input: 200, Output: 20, CacheRead: 0, CacheCreation: 200}, Turns: 4},
			{ID: "ss_b", NodeID: "n1", Role: "reviewer", Model: "m2", Attempt: 1, CostUSDMicros: 250_000, Tokens: contracts.Tokens{Input: 10, Output: 5, CacheRead: 30}, Turns: 3},
			{ID: "ss_old", NodeID: "n2", Role: "implementer", Model: "m1", Attempt: 1, CostUSDMicros: 100_000},
		},
		GateRuns: []store.GateRunRow{
			{ID: "g1", NodeID: "n1", Gate: "test", State: "failed", StartedAt: "2026-11-08T12:04:41.000Z", FinishedAt: "2026-11-08T12:04:51.000Z"},
			{ID: "g2", NodeID: "n1", Gate: "test", State: "passed", StartedAt: "2026-11-08T12:07:01.000Z", FinishedAt: "2026-11-08T12:07:21.000Z"},
			{ID: "g3", NodeID: "n1", Gate: "lint", State: "running", StartedAt: "2026-11-08T12:07:01.000Z"},
		},
	}
}

// AC2, AC3, AC4, AC5: the JSON of the report of the fixture journal is stable.
func TestReportGolden(t *testing.T) {
	out, err := buildReport("v1", reportSnapshot(), reportJournal())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	golden := filepath.Join("testdata", "report.golden.json")
	if *updateGolden {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("report:\n%s\nwant:\n%s", got, want)
	}
}

// AC2, AC3: the decisions of kluzo_decision and of the result come in one
// format, and the one delivered by both ways counts once.
func TestReportDecisionsHaveOneFormat(t *testing.T) {
	out, err := buildReport("v1", reportSnapshot(), reportJournal())
	if err != nil {
		t.Fatal(err)
	}
	want := []ReportDecision{
		{Issue: "1", Role: "implementer", Title: "UTC in the database", Rationale: "Convert at the edge."},
		{Issue: "1", Role: "implementer", Title: "Slots of 15 minutes", Rationale: "Matches the clinic."},
	}
	if !reflect.DeepEqual(out.Decisions, want) {
		t.Errorf("decisions = %+v, want %+v", out.Decisions, want)
	}
}

// The report lists, per node, the waits for an area that were warned.
func TestReportQueueWarnings(t *testing.T) {
	out, err := buildReport("v1", reportSnapshot(), reportJournal())
	if err != nil {
		t.Fatal(err)
	}
	want := []ReportQueueWarning{{At: "2026-11-08T12:04:10Z", QueueWarned: contracts.QueueWarned{WaitedMS: 1_860_000, Areas: []string{"app"}, Held: []string{"1"}}}}
	if got := out.Nodes[1].QueueWarnings; !reflect.DeepEqual(got, want) {
		t.Errorf("queue warnings = %+v, want %+v", got, want)
	}
	if got := out.Nodes[0].QueueWarnings; got == nil || len(got) != 0 {
		t.Errorf("a node without a warning must have an empty list, got %#v", got)
	}
}

// AC3, AC4: the failures are grouped by signature; a return of a journal
// before the signatures has none and is not counted.
func TestReportFailuresBySignature(t *testing.T) {
	out, err := buildReport("v1", reportSnapshot(), reportJournal())
	if err != nil {
		t.Fatal(err)
	}
	sig := core.NewSignature("gate_failed", "gate", "test", "--- FAIL: TestX (1s)")
	want := []ReportFailure{{Signature: *sig, Count: 2, Nodes: []string{"1", "3"}, First: "2026-11-08T12:05:00Z", Last: "2026-11-08T12:05:01Z"}}
	if !reflect.DeepEqual(out.Failures, want) {
		t.Errorf("failures = %+v, want %+v", out.Failures, want)
	}
	for _, r := range out.Nodes[0].Returns {
		if r.Kind == ReturnReview && r.Signature != nil {
			t.Errorf("a return without signature got one: %+v", r)
		}
	}
}

// AC1: the report reads the journal of a workspace, only for reading.
func TestReportReadsTheJournalOfTheWorkspace(t *testing.T) {
	e := newWorkspaceEnv(t)
	ctx := context.Background()
	p, err := project(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := place(e.host.Env, p, e.dir, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(pl.DB()), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, pl.DB())
	if err != nil {
		t.Fatal(err)
	}
	// Only the events the projections accept without the rest of the run.
	err = db.Tx(ctx, func(tx *store.Tx) error {
		for _, ev := range reportJournal()[:5] {
			if _, err := tx.Append(ev); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(pl.DB(), 0o444); err != nil {
		t.Fatal(err)
	}
	out, err := Report{Host: e.host}.Execute(ctx, ReportInput{ConfigDir: e.dir, Milestone: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Workspace != "ws_1" || len(out.Nodes) != 3 || out.DurationSeconds != 4 {
		t.Errorf("report = %+v", out)
	}
	if _, err := (Report{Host: e.host}).Execute(ctx, ReportInput{ConfigDir: e.dir, Milestone: "none"}); err == nil {
		t.Error("report of a milestone without workspace succeeded")
	}
}

// AC4: sessions without tokens and manifests (a v0.2-b journal) show null, not an error.
func TestReportWithoutTheNewFields(t *testing.T) {
	snap := reportSnapshot()
	snap.Sessions = []store.SessionRow{{ID: "ss_old", NodeID: "n2", Role: "implementer", Model: "m1", Attempt: 2, CostUSDMicros: 100_000}}
	var events []store.Event
	for _, e := range reportJournal() {
		if e.Kind != contracts.EventSessionStarted {
			events = append(events, e)
		}
	}
	out, err := buildReport("v1", snap, events)
	if err != nil {
		t.Fatal(err)
	}
	r := out.Cost.ByRole[0]
	if r.Tokens != nil || r.CacheRate != nil || r.Prompt != nil {
		t.Errorf("role usage = %+v, want null tokens, cache rate and prompt", r)
	}
	if s := out.Cost.TopSessions[0]; s.Tokens != nil || s.Turns != nil || s.CacheRate != nil {
		t.Errorf("session = %+v", s)
	}
	// AC3: the second attempt is rework.
	for _, n := range out.Nodes {
		if n.Issue == "2" && n.ReworkCostUSD != 0.1 {
			t.Errorf("rework = %v", n.ReworkCostUSD)
		}
	}
}

// AC1, AC2, AC3: cost per node, role and model, the dearest sessions and the prompt sizes.
func TestReportCost(t *testing.T) {
	out, err := buildReport("v1", reportSnapshot(), reportJournal())
	if err != nil {
		t.Fatal(err)
	}
	n1 := out.Nodes[0]
	if n1.Cost.CostUSD != 1.75 || n1.ReworkCostUSD != 0.5 || n1.Cost.Tokens.Input != 310 {
		t.Errorf("node 1 cost = %+v rework %v", n1.Cost, n1.ReworkCostUSD)
	}
	impl := out.Cost.ByRole[0]
	if impl.Key != "implementer" || impl.Prompt == nil || impl.Prompt.Max != 7000 || impl.Prompt.Avg != 5250 {
		t.Errorf("implementer usage = %+v prompt %+v", impl, impl.Prompt)
	}
	if got := *impl.CacheRate; got != 800.0/1400 {
		t.Errorf("cache rate = %v", got)
	}
	if len(out.Cost.ByModel) != 2 || len(out.Cost.TopSessions) != 4 || out.Cost.TopSessions[0].ID != "ss_a" {
		t.Errorf("cost = %+v", out.Cost)
	}
}

// oldJournal puts a schema 7 journal (migrations 1 to 7 only) where the
// workspace of milestone v1 keeps it; it returns the path and the hash of the file.
func oldJournal(t *testing.T, e workspaceEnv, version int) (string, [32]byte) {
	t.Helper()
	p, err := project(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := place(e.host.Env, p, e.dir, "v1")
	if err != nil {
		t.Fatal(err)
	}
	storetest.OldSchema(t, pl.DB(), version, reportJournal()[:5])
	b, err := os.ReadFile(pl.DB())
	if err != nil {
		t.Fatal(err)
	}
	return pl.DB(), sha256.Sum256(b)
}

// AC1, AC3, AC4, AC5: a journal of an older schema is read through a migrated
// copy; the original keeps its bytes and its version, and the copy is deleted.
func TestReportReadsAnOlderJournalThroughACopy(t *testing.T) {
	e := newWorkspaceEnv(t)
	ctx := context.Background()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	path, before := oldJournal(t, e, 7)
	out, err := Report{Host: e.host}.Execute(ctx, ReportInput{ConfigDir: e.dir, Milestone: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Workspace != "ws_1" || len(out.Nodes) != 3 || out.MigratedFrom != 7 || out.MigratedTo != 9 {
		t.Errorf("report = %+v", out)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(b) != before {
		t.Error("the original journal changed")
	}
	_, err = store.OpenReadOnly(ctx, path)
	var se *store.SchemaError
	if !errors.As(err, &se) || se.Current != 7 {
		t.Errorf("original schema after the report: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "*")); len(left) != 0 {
		t.Errorf("temporary copy left: %v", left)
	}
	j, err := json.Marshal(out)
	if err != nil || !json.Valid(j) {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(j, &m); err != nil || m["migrated_from"] != float64(7) {
		t.Errorf("json migrated_from = %v", m["migrated_from"])
	}
}

// AC3: a journal at the schema of the binary has no migrated_from.
func TestReportWithoutCopyHasNoMigratedFrom(t *testing.T) {
	out, err := json.Marshal(ReportOutput{})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["migrated_from"]; ok {
		t.Error("migrated_from present without a copy")
	}
}

// AC2, AC4: a journal of a newer schema is refused as before, with no copy left.
func TestReportRefusesANewerJournal(t *testing.T) {
	e := newWorkspaceEnv(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	oldJournal(t, e, 9)
	p, _ := project(e.dir)
	pl, _ := place(e.host.Env, p, e.dir, "v1")
	storetest.AddMigration(t, pl.DB(), 99)
	_, err := Report{Host: e.host}.Execute(context.Background(), ReportInput{ConfigDir: e.dir, Milestone: "v1"})
	if !errors.Is(err, store.ErrFutureSchema) || !errors.Is(err, store.ErrSchema) {
		t.Fatalf("err = %v", err)
	}
	if want := "database schema differs from this binary: database schema is newer than this binary: database at version 99, binary at 9"; !strings.HasSuffix(err.Error(), want) {
		t.Errorf("message = %q", err)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "*")); len(left) != 0 {
		t.Errorf("temporary copy left: %v", left)
	}
}

// The report compares the suggestion of the router with the outcome of the
// node, and shows what the router cost and what following it would have saved.
func TestReportRouting(t *testing.T) {
	cc := func(m string) contracts.RouteChoice { return contracts.RouteChoice{Harness: "claude-code", Model: m} }
	planned := contracts.RoutePair{Implementer: cc("sonnet"), Reviewer: cc("sonnet")}
	suggestion := &contracts.RouteSuggestion{RoutePair: contracts.RoutePair{Implementer: cc("haiku"), Reviewer: cc("sonnet")}, Confidence: 0.8, Reason: "small"}
	routedEvent := func(id, node string, p contracts.NodeRouted) store.Event {
		b, _ := json.Marshal(p)
		return store.Event{Header: store.Header{ID: id, TS: reportEpoch}, Kind: contracts.EventNodeRouted, NodeID: node, Payload: b}
	}
	events := []store.Event{
		routedEvent("ev_1", "n1", contracts.NodeRouted{Planned: planned, Suggestion: suggestion}),
		routedEvent("ev_2", "n2", contracts.NodeRouted{Planned: planned, Error: "the router did not deliver (max_turns)"}),
	}
	snap := store.Snapshot{
		Workspace: &store.WorkspaceRow{ID: "ws_1", State: "running"},
		Nodes: []store.NodeRow{
			{ID: "n1", IssueRef: "1", State: "integrated", Attempt: 1},
			{ID: "n2", IssueRef: "2", State: "running", Attempt: 1},
			{ID: "n3", IssueRef: "3", State: "running", Attempt: 1},
		},
		Sessions: []store.SessionRow{
			{ID: "ss_r", NodeID: "n1", Role: contracts.RouterRole, Model: "haiku", CostUSDMicros: 100_000},
			{ID: "ss_i", NodeID: "n1", Role: "implementer", Model: "sonnet", CostUSDMicros: 3_100_000},
			{ID: "ss_r2", NodeID: "n2", Role: contracts.RouterRole, Model: "haiku", CostUSDMicros: 50_000},
		},
	}
	out, err := buildReport("v1", snap, events)
	if err != nil {
		t.Fatal(err)
	}
	r := out.Nodes[0].Route
	if r == nil || !r.FirstPass || r.SameAsPlan || r.Attempts != 1 || r.CostUSD != 3.1 || r.RouterCostUSD != 0.1 || r.SavingsUSD == nil || *r.SavingsUSD < 2.06 || *r.SavingsUSD > 2.07 {
		t.Fatalf("node 1 route = %+v", r)
	}
	if f := out.Nodes[1].Route; f == nil || f.Suggestion != nil || f.Error == "" || f.SavingsUSD != nil || f.RouterCostUSD != 0.05 {
		t.Errorf("node 2 route = %+v", f)
	}
	if out.Nodes[2].Route != nil {
		t.Errorf("an unrouted node has a route: %+v", out.Nodes[2].Route)
	}
	tot := out.Routing
	if tot == nil || tot.Nodes != 2 || tot.Suggestions != 1 || tot.Failures != 1 || tot.RouterCostUSD < 0.149 || tot.RouterCostUSD > 0.151 || tot.NetSavingsUSD < 1.9 || tot.NetSavingsUSD > 1.92 {
		t.Errorf("routing = %+v", tot)
	}
	if out, _ := buildReport("v1", snap, nil); out.Routing != nil {
		t.Errorf("a milestone with no router has routing totals: %+v", out.Routing)
	}
}

// AC2 of the deps gate: the report shows what passed, what failed and the findings.
func TestReportGateFindings(t *testing.T) {
	out, err := buildReport("v1", reportSnapshot(), reportJournal())
	if err != nil {
		t.Fatal(err)
	}
	if g := out.Gates[0]; g.Gate != "test" || g.Runs != 2 || g.Passed != 1 || g.Failures != 1 || g.Findings != 2 {
		t.Errorf("gate = %+v", g)
	}
}
