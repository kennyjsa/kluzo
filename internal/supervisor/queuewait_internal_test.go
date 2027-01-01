package supervisor

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/store"
)

// A node waiting for an area past scheduler.queue_warn is journaled and
// notified once, naming the node and the areas; it is not repeated while it
// waits and it stops when the node leaves the queue; a new wait warns again
// (AC1, AC3). The clock is a fake one.
func TestQueueWaitWarnsOnce(t *testing.T) {
	ctx := context.Background()
	project, db, gen, clk := testJournal(t)
	var nodes []NewNode
	for _, ref := range []string{"1", "2"} {
		id, _ := gen.New(ids.Node, clk.Now())
		nodes = append(nodes, NewNode{ID: id, Added: contracts.NodeAdded{IssueRef: ref, Title: "n" + ref, Areas: []string{"db"}}})
	}
	if err := CreateWorkspace(ctx, db, gen, clk, NewWorkspace{Created: contracts.WorkspaceCreated{ID: "ws_1", Branch: "milestone/v1", BaseSHA: "x"}, Nodes: nodes}); err != nil {
		t.Fatal(err)
	}
	if got := project.Config.QueueWarnLimit(); got != 30*time.Minute {
		t.Fatalf("default limit: %v", got)
	}
	s := &Supervisor{d: Deps{DB: db, Clock: clk, IDs: gen, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, cfg: Config{Project: project}}

	snapAt := func(second core.NodeState) (store.Snapshot, core.Graph) {
		snap, err := db.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		snap.Nodes[0].State, snap.Nodes[1].State = core.NodeRunning, second
		g, err := snapshotGraph(snap)
		if err != nil {
			t.Fatal(err)
		}
		return snap, g
	}
	warnings := func() []store.Event {
		evs, err := db.Events(ctx, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		var out []store.Event
		for _, e := range evs {
			if e.Kind == contracts.EventQueueWarned {
				out = append(out, e)
			}
		}
		return out
	}
	step := func(second core.NodeState) {
		snap, g := snapAt(second)
		s.warnQueueWaits(ctx, snap, g)
	}

	step(core.NodeQueued)
	clk.Advance(29 * time.Minute)
	step(core.NodeQueued)
	if n := len(warnings()); n != 0 {
		t.Fatalf("below the limit: %d warnings", n)
	}
	clk.Advance(2 * time.Minute)
	step(core.NodeQueued)
	evs := warnings()
	if len(evs) != 1 || evs[0].NodeID != nodes[1].ID {
		t.Fatalf("at the limit: %+v", evs)
	}
	var p contracts.QueueWarned
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil || p.WaitedMS != (31*time.Minute).Milliseconds() || len(p.Areas) != 1 || p.Areas[0] != "db" || len(p.Held) != 1 || p.Held[0] != "1" {
		t.Fatalf("payload %+v, %v", p, err)
	}
	pending, err := db.PendingEffects(ctx, farFuture, 50)
	if err != nil {
		t.Fatal(err)
	}
	var body string
	for _, f := range pending {
		var ep effectPayload
		if err := json.Unmarshal(f.Payload, &ep); err == nil && ep.Do.Kind == core.EffectNotify {
			body = ep.Do.Body
		}
	}
	if want := "node #2 waits 31 min for the areas db, held by #1"; body != want {
		t.Errorf("notification %q, want %q", body, want)
	}

	clk.Advance(time.Hour)
	step(core.NodeQueued)
	if n := len(warnings()); n != 1 {
		t.Fatalf("repeated: %d warnings", n)
	}
	step(core.NodeRunning) // left the queue: nothing waits, nothing is warned
	clk.Advance(time.Hour)
	step(core.NodeRunning)
	if n := len(warnings()); n != 1 {
		t.Fatalf("after leaving the queue: %d warnings", n)
	}
	step(core.NodeQueued) // a new wait warns again
	if n := len(warnings()); n != 2 {
		t.Fatalf("new wait: %d warnings", n)
	}
}

// A limit of zero turns the warning off.
func TestQueueWaitOff(t *testing.T) {
	project, _, _, _ := testJournal(t)
	off := time.Duration(0)
	project.Config.Scheduler.QueueWarn = &off
	if got := project.Config.QueueWarnLimit(); got != 0 {
		t.Errorf("limit %v, want 0", got)
	}
}
