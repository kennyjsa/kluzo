package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// idleWatch tells how long a session has been silent: no event from the
// harness. It reports a stall once per period of silence; the next event
// starts a new period.
type idleWatch struct {
	clock clock.Clock
	limit time.Duration // zero: the watch is off

	mu      sync.Mutex
	last    time.Time
	kind    string // kind of the last event ("" before the first)
	stalled bool
}

func newIdleWatch(c clock.Clock, limit time.Duration) *idleWatch {
	return &idleWatch{clock: c, limit: limit, last: c.Now()}
}

// seen records an event of the harness.
func (w *idleWatch) seen(kind string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.last, w.kind, w.stalled = w.clock.Now(), kind, false
}

// check reports the silence and the kind of the last event, once per period
// of silence that reached the limit.
func (w *idleWatch) check() (idle time.Duration, kind string, stalled bool) {
	if w.limit <= 0 {
		return 0, "", false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	idle = w.clock.Now().Sub(w.last)
	if w.stalled || idle < w.limit {
		return 0, "", false
	}
	w.stalled = true
	return idle, w.kind, true
}

// stall journals session.stalled and notifies, in one transaction. The
// session is not cancelled: this only tells "stuck" from "slow".
func (s *Supervisor) stall(ctx context.Context, n store.NodeRow, session string, idle time.Duration, kind string) error {
	h, err := s.header()
	if err != nil {
		return err
	}
	id, err := s.d.IDs.New(ids.Effect, h.TS)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(contracts.SessionStalled{IdleMS: idle.Milliseconds(), LastKind: kind}) // plain data
	notify, _ := json.Marshal(effectPayload{Node: n.ID, Issue: n.IssueRef, Do: core.Effect{           // plain data
		Kind: core.EffectNotify, Key: "notify", Title: "Session stalled", Priority: ports.PriorityHigh,
		Body: fmt.Sprintf("node #%s: no event from the harness for %d min", n.IssueRef, int(idle.Minutes())),
	}})
	return s.d.DB.Tx(ctx, func(t *store.Tx) error {
		_, err := t.Append(store.Event{Header: h, Kind: contracts.EventSessionStalled, NodeID: n.ID, SessionID: session, Payload: payload},
			store.EffectSpec{ID: id, Kind: string(core.EffectNotify), Key: "notify", Payload: notify})
		return err
	})
}
