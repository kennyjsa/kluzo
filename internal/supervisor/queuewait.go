package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// warnQueueWaits journals queue.warned and notifies, once per node, when it
// has waited for an area longer than scheduler.queue_warn. A node that stops
// waiting is forgotten, so a later wait warns again. A failure is logged: the
// warning is not worth stopping the loop.
func (s *Supervisor) warnQueueWaits(ctx context.Context, snap store.Snapshot, g core.Graph) {
	limit := s.cfg.Project.Config.QueueWarnLimit()
	if limit <= 0 {
		return
	}
	waits := g.WaitingForArea()
	still := make(map[string]bool, len(waits))
	for _, w := range waits {
		n, _ := snap.NodeByIssue(w.Node) // the graph is made of the nodes of the snapshot
		still[n.ID] = true
		since, err := time.Parse(time.RFC3339Nano, n.UpdatedAt)
		if err != nil {
			s.d.Log.Warn("queue wait: bad node time", "node", n.ID, "err", err)
			continue
		}
		waited := s.d.Clock.Now().Sub(since)
		if waited < limit || s.queueWarned[n.ID] {
			continue
		}
		if err := s.queueWarn(ctx, n, w, waited); err != nil {
			s.d.Log.Warn("queue warning failed", "node", n.ID, "err", err)
			continue
		}
		if s.queueWarned == nil {
			s.queueWarned = map[string]bool{}
		}
		s.queueWarned[n.ID] = true
	}
	for id := range s.queueWarned {
		if !still[id] {
			delete(s.queueWarned, id)
		}
	}
}

// queueWarn journals queue.warned and the notification, in one transaction.
func (s *Supervisor) queueWarn(ctx context.Context, n store.NodeRow, w core.AreaWait, waited time.Duration) error {
	h, err := s.header()
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(contracts.QueueWarned{WaitedMS: waited.Milliseconds(), Areas: w.Areas, Held: w.Held}) // plain data
	notify, err := s.effectSpecs(h, n.ID, n.IssueRef, []core.Effect{{
		Kind: core.EffectNotify, Key: "notify", Title: "Node waits for an area", Priority: ports.PriorityHigh,
		Body: fmt.Sprintf("node #%s waits %d min for the areas %s, held by #%s",
			n.IssueRef, int(waited.Minutes()), strings.Join(w.Areas, ", "), strings.Join(w.Held, ", #")),
	}})
	if err != nil {
		return err
	}
	return s.d.DB.Tx(ctx, func(t *store.Tx) error {
		_, err := t.Append(store.Event{Header: h, Kind: contracts.EventQueueWarned, NodeID: n.ID, Payload: payload}, notify...)
		return err
	})
}
