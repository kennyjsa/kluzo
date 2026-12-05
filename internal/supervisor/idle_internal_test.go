package supervisor

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/store"
)

// A session silent for the limit is reported once per period of silence; an
// event starts a new period (AC1). The clock is a fake one.
func TestIdleWatchReportsOncePerSilence(t *testing.T) {
	clk := clock.NewManual(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
	w := newIdleWatch(clk, 10*time.Minute)
	steps := []struct {
		name    string
		do      func()
		stalled bool
		kind    string
		idle    time.Duration
	}{
		{"just started", func() {}, false, "", 0},
		{"below the limit", func() { clk.Advance(9 * time.Minute) }, false, "", 0},
		{"at the limit, before any event", func() { clk.Advance(time.Minute) }, true, "", 10 * time.Minute},
		{"same silence, not again", func() { clk.Advance(time.Hour) }, false, "", 0},
		{"event, new period", func() { w.seen("tool.call") }, false, "", 0},
		{"silent again", func() { clk.Advance(12 * time.Minute) }, true, "tool.call", 12 * time.Minute},
	}
	for _, st := range steps {
		st.do()
		idle, kind, stalled := w.check()
		if stalled != st.stalled || kind != st.kind || idle != st.idle {
			t.Errorf("%s: got (%v, %q, %v), want (%v, %q, %v)", st.name, idle, kind, stalled, st.idle, st.kind, st.stalled)
		}
	}
}

// A limit of zero turns the watch off.
func TestIdleWatchOff(t *testing.T) {
	clk := clock.NewManual(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
	w := newIdleWatch(clk, 0)
	clk.Advance(24 * time.Hour)
	if _, _, stalled := w.check(); stalled {
		t.Error("a watch with limit 0 reported a stall")
	}
}

// The stall is journaled with idle_ms and last_kind, and notifies; the
// default limit is 10 minutes and the role overrides it (AC1, AC2).
func TestStallJournalsAndNotifies(t *testing.T) {
	project, db, gen, clk := testJournal(t)
	if got := project.Config.IdleLimit(nil); got != 10*time.Minute {
		t.Errorf("default limit: %v", got)
	}
	off, thirty := 0, 30
	project.Config.Budgets.Node.IdleMinutes = &thirty
	role := &config.Role{}
	if got := project.Config.IdleLimit(role); got != 30*time.Minute {
		t.Errorf("node limit: %v", got)
	}
	role.Budget.IdleMinutes = &off
	if got := project.Config.IdleLimit(role); got != 0 {
		t.Errorf("role limit 0: %v", got)
	}

	s := &Supervisor{d: Deps{DB: db, Clock: clk, IDs: gen}}
	ctx := context.Background()
	if err := s.stall(ctx, store.NodeRow{}, "ss_1", 11*time.Minute, "tool.call"); err != nil {
		t.Fatal(err)
	}
	evs, err := db.Events(ctx, 0, 10)
	if err != nil || len(evs) != 1 || evs[0].Kind != contracts.EventSessionStalled {
		t.Fatalf("events: %v, %v", evs, err)
	}
	var p contracts.SessionStalled
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil || p.IdleMS != 11*60*1000 || p.LastKind != "tool.call" {
		t.Errorf("payload: %+v, %v", p, err)
	}
	fx, err := db.PendingEffects(ctx, clk.Now(), 10)
	if err != nil || len(fx) != 1 || fx[0].Kind != "notify" {
		t.Errorf("effects: %v, %v", fx, err)
	}
}
