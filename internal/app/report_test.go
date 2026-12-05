package app

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/store"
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
	add(0, contracts.EventWorkspaceCreated, "", "", contracts.WorkspaceCreated{ID: "ws_1", Branch: "milestone/v1", BaseSHA: "abc", BudgetUSDMicros: 10_000_000})
	add(1, contracts.EventWorkspaceTransition, "", "", contracts.WorkspaceTransition{From: "", To: "refining", Reason: "create"})
	for i, n := range []string{"n1", "n2", "n3"} {
		add(2+i, contracts.EventNodeAdded, n, "", contracts.NodeAdded{IssueRef: string(rune('1' + i)), Title: "Node " + n, Areas: []string{"app"}})
	}
	add(10, contracts.EventPlanApproved, "", "", contracts.PlanApproved{PlanVersion: 1, By: "ana"})
	tr(20, "n1", "planned", "ready", "deps_satisfied", 0, 0, "", "")
	tr(30, "n1", "ready", "running", "dispatched", 1, 0, "", "")
	tr(130, "n1", "running", "in_review", "implementer_done", 1, 0, "", "")
	tr(160, "n1", "in_review", "running", "review_rejected", 1, 1, "", "0 unmet criteria and 2 open findings (F1 major at a.go:3: x; F2 minor at b.go:9: y)")
	tr(260, "n1", "running", "in_review", "implementer_done", 1, 1, "", "")
	tr(280, "n1", "in_review", "gating", "review_approved", 1, 1, "", "")
	add(281, contracts.EventGateStarted, "n1", "", contracts.GateRun{Gate: "test", SHA: "s1"})
	add(291, contracts.EventGateFinished, "n1", "", contracts.GateRun{Gate: "test", SHA: "s1", State: "failed"})
	tr(300, "n1", "gating", "running", "gate_failed", 1, 1, "", "gates failed: test")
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
