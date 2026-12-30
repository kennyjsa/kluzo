package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// A decision taken on a node another process moved meanwhile is not stored
// on the old state: it is taken again on the node as it is, here refused.
// kluzo node cancel that read the node ready, while kluzo run dispatched it,
// does not cancel a running node.
func TestDecisionOnANodeThatMovedMeanwhile(t *testing.T) {
	ctx := context.Background()
	project, db, gen, clk := testJournal(t)
	node, _ := gen.New(ids.Node, clk.Now())
	if err := CreateWorkspace(ctx, db, gen, clk, NewWorkspace{
		Created: contracts.WorkspaceCreated{ID: "ws_1", Branch: "milestone/v1", BaseSHA: "x"},
		Nodes:   []NewNode{{ID: node, Added: contracts.NodeAdded{IssueRef: "1", Title: "A", Areas: []string{"a"}}}},
	}); err != nil {
		t.Fatal(err)
	}
	s, err := person(db, gen, clk, project)
	if err != nil {
		t.Fatal(err)
	}
	read := func() store.NodeRow {
		snap, err := db.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n, err := snap.Node(node)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := s.decide(ctx, read(), core.Ready{}, nil); err != nil {
		t.Fatal(err)
	}
	stale := read() // kluzo node cancel read it ready
	if err := s.decide(ctx, read(), core.Dispatch{}, nil); err != nil {
		t.Fatal(err) // the loop dispatched it meanwhile
	}
	if err := s.decide(ctx, stale, core.Cancel{By: "kenny"}, nil); !errors.Is(err, core.ErrInvalidTransition) {
		t.Errorf("cancel of a node dispatched meanwhile: %v", err)
	}
	if n := read(); n.State != core.NodeRunning || n.Attempt != 1 {
		t.Errorf("node %s attempt %d", n.State, n.Attempt)
	}
}

// A person cannot retry a blocked node while another node holds the work slot,
// nor into the merge queue while another integrates; unblocking needs no slot; a
// dependent that is final does not stop a cancel; a proposal of a workspace
// that is over is not decided.
func TestPersonDecisionsRespectTheSlotAndTheQueue(t *testing.T) {
	ctx := context.Background()
	project, db, gen, clk := testJournal(t)
	a, _ := gen.New(ids.Node, clk.Now())
	b, _ := gen.New(ids.Node, clk.Now())
	if err := CreateWorkspace(ctx, db, gen, clk, NewWorkspace{
		Created: contracts.WorkspaceCreated{ID: "ws_1", Branch: "milestone/v1", BaseSHA: "x"},
		Nodes: []NewNode{{ID: a, Added: contracts.NodeAdded{IssueRef: "1", Title: "A", Areas: []string{"a"}}},
			{ID: b, Added: contracts.NodeAdded{IssueRef: "2", Title: "B", Areas: []string{"b"}}}},
		Edges: []core.Edge{{From: "1", To: "2", Kind: contracts.EdgeBlocks, Source: core.EdgeSourcePlan}},
	}); err != nil {
		t.Fatal(err)
	}
	move := func(node string, evs ...core.NodeEvent) {
		t.Helper()
		if err := db.Tx(ctx, func(x *store.Tx) error {
			for _, ev := range evs {
				id, _ := gen.New(ids.Event, clk.Now())
				if _, err := x.TransitionNode(node, ev, core.Limits{MaxAttempts: 3}, "", store.Header{ID: id, TS: clk.Now()}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	ready, dispatch := core.NodeEvent{Trigger: core.TriggerDepsSatisfied}, core.NodeEvent{Trigger: core.TriggerDispatched}
	move(a, ready, dispatch, core.NodeEvent{Trigger: core.TriggerBlock, Reason: core.BlockedTriage})
	move(b, ready, dispatch) // dispatched while #1 was blocked
	if err := DecideNode(ctx, db, gen, clk, project, "1", core.Retry{}); !errors.Is(err, core.ErrInvalidTransition) || !strings.Contains(err.Error(), "#2 is running") {
		t.Errorf("retry while #2 runs: %v", err)
	}
	// A blocked node holds no slot: the human decision to unblock it does not need one.
	if err := DecideNode(ctx, db, gen, clk, project, "1", core.Unblock{}); err != nil {
		t.Errorf("unblock while #2 runs: %v", err)
	}
	move(a, core.NodeEvent{Trigger: core.TriggerBlock, Reason: core.BlockedTriage})
	move(b, core.NodeEvent{Trigger: core.TriggerFail})
	if err := DecideNode(ctx, db, gen, clk, project, "1", core.Cancel{By: "kenny"}); err != nil {
		t.Errorf("cancel with a failed dependent: %v", err)
	}
	if err := MoveWorkspace(ctx, db, gen, clk, core.TriggerCancelAll); err != nil {
		t.Fatal(err)
	}
	created, _ := json.Marshal(contracts.ProposalCreated{ProposalID: "pp_1", Kind: contracts.ProposalChange, Payload: json.RawMessage(`{"changes":[]}`)})
	if err := db.Tx(ctx, func(x *store.Tx) error {
		id, _ := gen.New(ids.Event, clk.Now())
		_, err := x.Append(store.Event{Header: store.Header{ID: id, TS: clk.Now()}, Kind: contracts.EventProposalCreated, NodeID: a, Payload: created})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := DecideProposal(ctx, db, gen, clk, project, "pp_1", true, "kenny"); !errors.Is(err, core.ErrInvalidTransition) || !strings.Contains(err.Error(), "cancelled") {
		t.Errorf("proposal of a cancelled workspace: %v", err)
	}
}

// testJournal is the default project and an empty journal.
func testJournal(t *testing.T) (*config.Project, *store.DB, *ids.Generator, *clock.Manual) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".kluzo")
	if _, err := config.Init(dir, "github"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "kluzo.yaml"))
	raw = []byte(strings.NewReplacer("__PROJECT_NAME__", "demo", "OWNER/REPO", "acme/demo").Replace(string(raw)))
	if err := os.WriteFile(filepath.Join(dir, "kluzo.yaml"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	project, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return project, db, ids.NewGenerator(rand.Reader), clock.NewManual(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
}

// slotFree: the dispatch and the retry need the slot and no area in conflict;
// a blocked node holds neither the slot nor areas (ADR 0028, D5).
func TestSlotFree(t *testing.T) {
	nodes := func(others ...store.NodeSlot) []store.NodeSlot {
		return append([]store.NodeSlot{{ID: "me", Issue: "1", State: core.NodeBlocked, Areas: []string{"a"}}}, others...)
	}
	tests := []struct {
		name  string
		nodes []store.NodeSlot
		to    core.NodeState
		ok    bool
	}{
		{"blocked node alone", nodes(), core.NodeRunning, true},
		{"other blocked in another area", nodes(store.NodeSlot{ID: "o", Issue: "2", State: core.NodeBlocked, Areas: []string{"b"}}), core.NodeRunning, true},
		{"other blocked in the same area", nodes(store.NodeSlot{ID: "o", Issue: "2", State: core.NodeBlocked, Areas: []string{"a"}}), core.NodeRunning, true},
		{"other running", nodes(store.NodeSlot{ID: "o", Issue: "2", State: core.NodeRunning, Areas: []string{"b"}}), core.NodeRunning, false},
		{"other queued in the same area", nodes(store.NodeSlot{ID: "o", Issue: "2", State: core.NodeQueued, Areas: []string{"a"}}), core.NodeRunning, false},
		{"other integrating", nodes(store.NodeSlot{ID: "o", Issue: "2", State: core.NodeIntegrating, Areas: []string{"b"}}), core.NodeIntegrating, false},
		{"cancel needs nothing", nodes(store.NodeSlot{ID: "o", Issue: "2", State: core.NodeRunning, Areas: []string{"a"}}), core.NodeCancelled, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := slotFree(tt.nodes, "me", tt.to, 1)
			if (err == nil) != tt.ok || err != nil && !errors.Is(err, core.ErrInvalidTransition) {
				t.Errorf("slotFree = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

// With max_parallel 2 the dispatch and the retry need a slot only when two
// other nodes are in work; the area conflict still holds (ADR 0028, D5).
func TestSlotFreeWithSeveralSlots(t *testing.T) {
	me := store.NodeSlot{ID: "me", Issue: "1", State: core.NodeBlocked, Areas: []string{"a"}}
	other := func(id string, state core.NodeState, area string) store.NodeSlot {
		return store.NodeSlot{ID: id, Issue: id, State: state, Areas: []string{area}}
	}
	tests := []struct {
		name   string
		others []store.NodeSlot
		ok     bool
	}{
		{"one in work", []store.NodeSlot{other("2", core.NodeRunning, "b")}, true},
		{"two in work", []store.NodeSlot{other("2", core.NodeRunning, "b"), other("3", core.NodeGating, "c")}, false},
		{"one in work and one blocked", []store.NodeSlot{other("2", core.NodeInReview, "b"), other("3", core.NodeBlocked, "c")}, true},
		{"one in work in the same area", []store.NodeSlot{other("2", core.NodeRunning, "a")}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := slotFree(append([]store.NodeSlot{me}, tt.others...), "me", core.NodeRunning, 2)
			if (err == nil) != tt.ok || err != nil && !errors.Is(err, core.ErrInvalidTransition) {
				t.Errorf("slotFree = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

// A node blocked on budget releases its areas: the retry waits for the areas
// like a queued node (it is refused while a node in work holds them) and goes
// back once they are free (AC2).
func TestRetryOfABlockedNodeWaitsForTheAreas(t *testing.T) {
	me := store.NodeSlot{ID: "me", Issue: "1", State: core.NodeBlocked, Areas: []string{"a"}}
	for _, tt := range []struct {
		name  string
		other core.NodeState
		ok    bool
	}{
		{"a node in work holds the area", core.NodeRunning, false},
		{"a queued node holds the area", core.NodeQueued, false},
		{"another blocked node does not", core.NodeBlocked, true},
		{"an integrated node does not", core.NodeIntegrated, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			other := store.NodeSlot{ID: "o", Issue: "2", State: tt.other, Areas: []string{"a"}}
			err := slotFree([]store.NodeSlot{me, other}, "me", core.NodeRunning, 3)
			if (err == nil) != tt.ok || err != nil && !errors.Is(err, core.ErrInvalidTransition) {
				t.Errorf("slotFree = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

// A rate limit waits minutes, 60 s doubling; the other causes wait as any
// effect does (ADR 0028).
func TestSessionBackoff(t *testing.T) {
	tests := []struct {
		cause ports.Cause
		run   int
		want  time.Duration
	}{
		{ports.CauseRateLimit, 1, time.Minute},
		{ports.CauseRateLimit, 2, 2 * time.Minute},
		{ports.CauseRateLimit, 3, 4 * time.Minute},
		{ports.CauseRateLimit, 9, 10 * time.Minute},
		{ports.CauseRuntime, 1, time.Second},
		{ports.CauseRuntime, 2, 2 * time.Second},
	}
	for _, tt := range tests {
		if got := sessionBackoff(tt.cause, tt.run); got != tt.want {
			t.Errorf("sessionBackoff(%s, %d) = %v, want %v", tt.cause, tt.run, got, tt.want)
		}
	}
}

// With max_parallel 2, a queued node and a running one fill the slots: the
// return from blocked of a third and the dispatch of a fourth give the same
// answer, because both use core.HoldsSlot (ADR 0028, D5).
func TestSlotFreeAgreesWithDispatch(t *testing.T) {
	node := func(id string, s core.NodeState, area string) store.NodeSlot {
		return store.NodeSlot{ID: id, Issue: id, State: s, Areas: []string{area}}
	}
	tests := []struct {
		name   string
		others []store.NodeSlot
		free   bool
	}{
		{"queued and running", []store.NodeSlot{node("1", core.NodeQueued, "a"), node("2", core.NodeRunning, "b")}, false},
		{"only running", []store.NodeSlot{node("2", core.NodeRunning, "b")}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := core.Graph{Nodes: map[string]core.GraphNode{"4": {ID: "4", State: core.NodeReady, Areas: []string{"d"}}}}
			nodes := []store.NodeSlot{node("3", core.NodeBlocked, "c"), node("4", core.NodeReady, "d")}
			for _, o := range tt.others {
				g.Nodes[o.ID] = core.GraphNode{ID: o.ID, State: o.State, Areas: o.Areas}
				nodes = append(nodes, o)
			}
			g.Nodes["3"] = core.GraphNode{ID: "3", State: core.NodeBlocked, Areas: []string{"c"}}
			dispatched := len(g.NextToDispatch(2)) > 0
			retry := slotFree(nodes, "3", core.NodeRunning, 2) == nil
			dispatch := slotFree(nodes, "4", core.NodeRunning, 2) == nil
			if retry != tt.free || dispatch != tt.free || dispatched != tt.free {
				t.Errorf("retry %v, dispatch %v, NextToDispatch %v; want all %v", retry, dispatch, dispatched, tt.free)
			}
		})
	}
}
