package supervisor_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// The life of a workspace from its plan: created awaiting approval (the
// milestone branch is made ready, nothing runs), approved by a person (the
// plan is committed on the milestone branch and pushed), started, run to
// ready to merge; after the human merge, Run returns on its own.
func TestWorkspaceFromPlan(t *testing.T) {
	e := newEnvWith(t, envOpts{fromPlan: true}, impl(implemented()), rev(reviewed(true, nil)))
	ctx := context.Background()
	e.drain()
	snap, _ := e.db.Snapshot(ctx)
	if snap.Workspace.State != core.WorkspaceAwaitingApproval || snap.Workspace.Milestone != core.MilestoneDone || len(e.moves()) != 0 {
		t.Fatalf("before the approval: workspace %s, milestone %s, moves %v", snap.Workspace.State, snap.Workspace.Milestone, e.moves())
	}
	plan := []byte("version: 1\nmilestone: v1\n")
	if err := supervisor.ApprovePlan(ctx, e.db, ids.NewGenerator(rand.Reader), e.clock, supervisor.PlanApproval{
		Approved: contracts.PlanApproved{PlanVersion: 1, By: "kenny"}, Path: ".kluzo/plans/v1.yaml", Content: plan,
	}); err != nil {
		t.Fatal(err)
	}
	approved := e.events(contracts.EventPlanApproved)
	if len(approved) != 1 {
		t.Fatal("plan.approved not journaled")
	}
	// The approval gives the node its first label, orch/ready (no
	// dependency), without a comment (state-machine.md, labels).
	pending, err := e.db.PendingEffects(ctx, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 50)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, f := range pending {
		var p struct {
			Issue string      `json:"issue"`
			Do    core.Effect `json:"do"`
		}
		_ = json.Unmarshal(f.Payload, &p)
		kinds = append(kinds, f.Kind+":"+p.Issue+":"+p.Do.Label)
	}
	if want := []string{"git.plan::", "tracker.set_label:" + e.issue + ":orch/ready"}; !slices.Equal(kinds, want) {
		t.Errorf("effects of the approval = %v, want %v", kinds, want)
	}
	e.drain()
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
		t.Fatalf("node %s, moves %v", n.State, e.moves())
	}
	// The commit says who approved it and when, with the values of plan.approved (Q64).
	stamped := "version: 1\nmilestone: v1\napproved_by: \"kenny\"\napproved_at: " + approved[0].TS.UTC().Format("2006-01-02T15:04:05.000Z") + "\n"
	if got := e.git(e.bare(), "show", "milestone/v1:.kluzo/plans/v1.yaml"); got+"\n" != stamped {
		t.Errorf("plan on the remote milestone = %q, want %q", got, stamped)
	}
	if !strings.Contains(e.git(e.bare(), "log", "--format=%s", "milestone/v1"), "docs(plan): approve plan v1") {
		t.Error("no commit of the plan")
	}
	snap, _ = e.db.Snapshot(ctx)
	if err := e.scm.Merge(snap.Workspace.PR.Ref); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Hour)
	done := make(chan error, 1)
	go func() { done <- e.sup.Run(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return after the workspace was merged")
	}
	if snap, _ = e.db.Snapshot(ctx); snap.Workspace.State != core.WorkspaceMerged {
		t.Errorf("workspace %s", snap.Workspace.State)
	}
}

// The supervisor refuses to start without any of its required dependencies:
// a production assembly that forgets one fails here, not in the middle of a
// milestone.
func TestNewNeedsEveryDependency(t *testing.T) {
	dir := t.TempDir()
	makeRepo(t, filepath.Join(dir, "repo"))
	full, cfg := assemble(t, dir, deps{db: openDB(t, filepath.Join(dir, "state.db")), clock: clock.NewManual(epoch), ids: ids.NewGenerator(rand.Reader),
		tracker: fakes.NewTracker(clock.NewManual(epoch)), runtime: &script{t: t}, gates: fakes.NewGates(), notifier: &fakes.Notifier{}}, "1", "")
	optional := map[string]bool{"GitToken": true, "Log": true, "CodeMap": true, "Others": true}
	typ := reflect.TypeOf(full)
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		if optional[name] {
			continue
		}
		d := full
		reflect.ValueOf(&d).Elem().Field(i).SetZero()
		if _, err := supervisor.New(d, cfg); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("without %s: %v", name, err)
		}
	}
	if _, err := supervisor.New(full, cfg); err != nil {
		t.Errorf("with every dependency: %v", err)
	}
}

// kluzo effect retry: scm.open_pr fails for good (a token without Pull
// requests); once the cause is fixed, the retry returns it to pending with the
// same idempotency key, and the PR is opened once (data-model.md).
func TestRetryFailedEffect(t *testing.T) {
	e := newEnvWith(t, envOpts{}, impl(implemented()), rev(reviewed(true, nil)))
	ctx := context.Background()
	e.scm.openPRErr = fmt.Errorf("403 Resource not accessible by integration: %w", ports.ErrPermanent)
	e.drain()
	failed, err := e.db.FailedEffects(ctx)
	if err != nil || len(failed) != 1 || failed[0].Kind != string(core.EffectOpenPR) || len(e.events(contracts.EventEffectFailed)) != 1 {
		t.Fatalf("failed effects %+v, %v", failed, err)
	}
	if snap, _ := e.db.Snapshot(ctx); snap.Workspace.State != core.WorkspaceClosing {
		t.Fatalf("workspace %s, want closing", snap.Workspace.State)
	}
	e.scm.openPRErr = nil
	gen := ids.NewGenerator(rand.Reader)
	if err := supervisor.RetryEffects(ctx, e.db, gen, e.clock, []string{failed[0].ID}, "kenny"); err != nil {
		t.Fatal(err)
	}
	if err := supervisor.RetryEffects(ctx, e.db, gen, e.clock, []string{failed[0].ID}, "kenny"); err == nil {
		t.Error("a pending effect was retried")
	}
	retried := e.events(contracts.EventEffectRetried)
	var p contracts.EffectRetried
	if len(retried) != 1 || json.Unmarshal(retried[0].Payload, &p) != nil || p != (contracts.EffectRetried{EffectID: failed[0].ID, Kind: "scm.open_pr", By: "kenny"}) {
		t.Fatalf("effect.retried = %+v", retried)
	}
	e.drain()
	snap, _ := e.db.Snapshot(ctx)
	if snap.Workspace.State != core.WorkspaceReadyToMerge || snap.Workspace.PR.Ref != "1" || len(e.events(contracts.EventPROpened)) != 1 {
		t.Fatalf("workspace %s, PR %+v", snap.Workspace.State, snap.Workspace.PR)
	}
	if _, err := e.scm.PR(ctx, "2"); err == nil {
		t.Error("a second PR was opened")
	}
	if len(e.scm.prKeys) != 2 || e.scm.prKeys[0] != e.scm.prKeys[1] || e.scm.prKeys[0] != failed[0].IdemKey {
		t.Errorf("idempotency keys of OpenPR = %v, want twice %s", e.scm.prKeys, failed[0].IdemKey)
	}
}

// Edges are journaled with the source they carry: the tracker or the plan.
func TestCreateWorkspaceRecordsTheEdgeSource(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "state.db"))
	gen := ids.NewGenerator(rand.Reader)
	clk := clock.NewManual(epoch)
	var nodes []supervisor.NewNode
	for _, ref := range []string{"1", "2", "3"} {
		id, _ := gen.New(ids.Node, epoch)
		nodes = append(nodes, supervisor.NewNode{ID: id, Added: contracts.NodeAdded{IssueRef: ref, Title: ref, Areas: []string{"agenda"}}})
	}
	err := supervisor.CreateWorkspace(context.Background(), db, gen, clk, supervisor.NewWorkspace{
		Created: contracts.WorkspaceCreated{ID: "ws_1", Branch: "milestone/v1", BaseSHA: "x"},
		Nodes:   nodes,
		Edges: []core.Edge{
			{From: "1", To: "2", Kind: contracts.EdgeBlocks, Source: core.EdgeSourcePlan},
			{From: "1", To: "3", Kind: contracts.EdgeContract, Source: core.EdgeSourceTracker},
			{From: "2", To: "3", Kind: contracts.EdgeBlocks, Source: core.EdgeSourcePlan},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	evs, err := db.Events(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ev := range evs {
		if ev.Kind != contracts.EventEdgeAdded {
			continue
		}
		var p contracts.EdgeAdded
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Kind+":"+p.Source)
	}
	if want := []string{"blocks:plan", "contract:tracker", "blocks:plan"}; !slices.Equal(got, want) {
		t.Errorf("edge.added kind:source = %v, want %v", got, want)
	}
}

// An edge without a source is refused: every edge.added says where it came from (AC5).
func TestCreateWorkspaceRefusesAnEdgeWithoutSource(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "state.db"))
	gen := ids.NewGenerator(rand.Reader)
	var nodes []supervisor.NewNode
	for _, ref := range []string{"1", "2"} {
		id, _ := gen.New(ids.Node, epoch)
		nodes = append(nodes, supervisor.NewNode{ID: id, Added: contracts.NodeAdded{IssueRef: ref, Title: ref, Areas: []string{"agenda"}}})
	}
	err := supervisor.CreateWorkspace(context.Background(), db, gen, clock.NewManual(epoch), supervisor.NewWorkspace{
		Created: contracts.WorkspaceCreated{ID: "ws_1", Branch: "milestone/v1", BaseSHA: "x"},
		Nodes:   nodes,
		Edges:   []core.Edge{{From: "1", To: "2", Kind: contracts.EdgeBlocks}},
	})
	if err == nil || !strings.Contains(err.Error(), "source") {
		t.Fatalf("err = %v, want a refusal naming the source", err)
	}
	if evs, _ := db.Events(context.Background(), 0, 100); len(evs) != 0 {
		t.Errorf("%d events journaled by a refused creation", len(evs))
	}
}

// A workspace planned with base: starts its branch from the head of the base
// milestone, not from main (AC2 of the base).
func TestMilestoneBranchStartsFromTheBase(t *testing.T) {
	e := newEnvWith(t, envOpts{fromPlan: true, base: true})
	e.drain()
	snap, _ := e.db.Snapshot(context.Background())
	if snap.Workspace.Milestone != core.MilestoneDone {
		t.Fatalf("milestone %s", snap.Workspace.Milestone)
	}
	base := e.git(e.bare(), "rev-parse", "milestone/v0")
	if got := e.git(e.bare(), "rev-parse", "milestone/v1"); got != base || got == e.git(e.bare(), "rev-parse", "main") {
		t.Errorf("milestone/v1 = %s, want the head of milestone/v0 %s", got, base)
	}
	if got := e.git(e.repo, "show", "milestone/v1:BASE.md"); got != "base" {
		t.Errorf("BASE.md in the local branch = %q", got)
	}
}
