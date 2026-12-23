package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// tsLayout is the journal timestamp format: UTC, millisecond precision
// (docs/contracts/events.md).
const tsLayout = "2006-01-02T15:04:05.000Z"

func formatTS(t time.Time) string { return t.UTC().Format(tsLayout) }

// Header identifies a journal entry. The id and the time come from the caller
// (platform/ids and platform/clock), so the store never reads the clock.
type Header struct {
	ID string // ev_<ulid>
	TS time.Time
}

// Event is one journal entry.
type Event struct {
	Header
	Seq       int64 // assigned by the journal; zero when appending
	Kind      string
	NodeID    string // empty for workspace events
	SessionID string
	Payload   json.RawMessage
}

// EffectSpec asks for an external effect to be queued with the event that
// causes it (ADR 0013).
type EffectSpec struct {
	ID      string // ef_<ulid>
	Kind    string // 'tracker.set_label', 'tracker.comment', 'session.start', …
	Key     string // identifies the effect within its event
	Payload json.RawMessage
}

// IdemKey is the idempotency key adapters use to detect a repeated execution:
// it derives from the event that caused the effect.
func IdemKey(eventID, key string) string { return eventID + "/" + key }

// Append writes the event to the journal, applies it to the projections and
// queues the effects, all in this transaction. It returns the event's seq.
// An event id already in the journal is rejected with ErrDuplicateEvent, which
// makes a replayed step harmless.
func (t *Tx) Append(e Event, effects ...EffectSpec) (int64, error) {
	var exists int
	err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(1) FROM events WHERE id = ?`, e.ID).Scan(&exists)
	if err != nil {
		return 0, fmt.Errorf("check event %s: %w", e.ID, err)
	}
	if exists > 0 {
		return 0, fmt.Errorf("%w: %s", ErrDuplicateEvent, e.ID)
	}
	res, err := t.tx.ExecContext(t.ctx,
		`INSERT INTO events (id, ts, kind, node_id, session_id, payload) VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?)`,
		e.ID, formatTS(e.TS), e.Kind, e.NodeID, e.SessionID, string(e.Payload))
	if err != nil {
		return 0, fmt.Errorf("append %s: %w", e.Kind, err)
	}
	e.Seq, err = res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := t.project(e); err != nil {
		return 0, fmt.Errorf("project %s (%s): %w", e.Kind, e.ID, err)
	}
	for _, f := range effects {
		if err := t.queue(f, IdemKey(e.ID, f.Key), e.Seq, e.TS); err != nil {
			return 0, fmt.Errorf("queue effect %s of %s: %w", f.Key, e.ID, err)
		}
	}
	return e.Seq, nil
}

// queue inserts a pending effect on the event seq, with its idempotency key.
func (t *Tx) queue(f EffectSpec, idemKey string, seq int64, at time.Time) error {
	_, err := t.tx.ExecContext(t.ctx,
		`INSERT INTO effects (id, idem_key, event_seq, kind, payload, state, created_at) VALUES (?, ?, ?, ?, ?, 'pending', ?)`,
		f.ID, idemKey, seq, f.Kind, string(f.Payload), formatTS(at))
	return err
}

// queryEvents reads up to limit entries with seq greater than after, in order,
// of one node when node is set. A limit of zero or less means no limit.
func queryEvents(ctx context.Context, q querier, after int64, limit int, node string) ([]Event, error) {
	query := `SELECT seq, id, ts, kind, COALESCE(node_id, ''), COALESCE(session_id, ''), payload FROM events WHERE seq > ?`
	args := []any{after}
	if node != "" {
		query += ` AND node_id = ?`
		args = append(args, node)
	}
	query += ` ORDER BY seq`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	var out []Event
	err := each(ctx, q, query, args, func(rows *sql.Rows) error {
		var e Event
		var ts, payload string
		if err := rows.Scan(&e.Seq, &e.ID, &ts, &e.Kind, &e.NodeID, &e.SessionID, &payload); err != nil {
			return err
		}
		var err error
		if e.TS, err = time.Parse(tsLayout, ts); err != nil {
			return fmt.Errorf("event %s: bad timestamp %q: %w", e.ID, ts, err)
		}
		e.Payload = json.RawMessage(payload)
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	return out, nil
}

// Events returns up to limit journal entries with seq greater than after.
func (d *DB) Events(ctx context.Context, after int64, limit int) ([]Event, error) {
	return queryEvents(ctx, d.sql, after, limit, "")
}

// ErrNoCreated means the journal does not start with workspace.created.
var ErrNoCreated = errors.New("the journal does not start with workspace.created")

// Created reads the workspace.created that opens the journal.
func (d *DB) Created(ctx context.Context) (contracts.WorkspaceCreated, error) {
	var c contracts.WorkspaceCreated
	evs, err := d.Events(ctx, 0, 1)
	if err != nil {
		return c, err
	}
	if len(evs) == 0 || evs[0].Kind != contracts.EventWorkspaceCreated {
		return c, ErrNoCreated
	}
	return c, json.Unmarshal(evs[0].Payload, &c)
}

// NodeEvents returns the journal entries of one node, in order.
func (d *DB) NodeEvents(ctx context.Context, node string) ([]Event, error) {
	return queryEvents(ctx, d.sql, 0, 0, node)
}

// LastSeq returns the seq of the last journal entry, or zero when the journal
// is empty. It reads no payload.
func (d *DB) LastSeq(ctx context.Context) (int64, error) {
	var seq int64
	if err := d.sql.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("read last seq: %w", err)
	}
	return seq, nil
}

// MilestoneSyncs lists the syncs of main into the milestone branch the events
// record, oldest first.
func MilestoneSyncs(events []Event) ([]contracts.MilestoneSynced, error) {
	var out []contracts.MilestoneSynced
	for _, e := range events {
		if e.Kind != contracts.EventMilestoneSynced {
			continue
		}
		var p contracts.MilestoneSynced
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, fmt.Errorf("event %s: %w", e.ID, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// Decision is a choice an agent took under ambiguity, from the journal.
type Decision struct {
	NodeID    string
	Role      string
	Title     string
	Rationale string
}

// Decisions lists the decisions of the events, oldest first, in one format:
// those recorded by kluzo_decision (decision.recorded) and those the sessions
// delivered in the decisions of their kluzo_result (session.finished). A
// decision that comes by both ways, or twice, with the same node, title and
// rationale counts once.
func Decisions(events []Event) ([]Decision, error) {
	var out []Decision
	seen := map[Decision]bool{}
	add := func(d Decision) {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	roles := map[string]string{} // session id -> role
	for _, e := range events {
		switch e.Kind {
		case contracts.EventSessionStarted:
			var p contracts.SessionStarted
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, fmt.Errorf("event %s: %w", e.ID, err)
			}
			roles[e.SessionID] = p.Role
		case contracts.EventDecisionRecorded:
			var p contracts.DecisionRecorded
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, fmt.Errorf("event %s: %w", e.ID, err)
			}
			add(Decision{NodeID: e.NodeID, Role: p.Author, Title: p.Title, Rationale: p.Rationale})
		case contracts.EventSessionFinished:
			var p struct {
				Result struct {
					Decisions []struct{ Title, Rationale string } `json:"decisions"`
				} `json:"result"`
			}
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, fmt.Errorf("event %s: %w", e.ID, err)
			}
			for _, d := range p.Result.Decisions {
				add(Decision{NodeID: e.NodeID, Role: roles[e.SessionID], Title: d.Title, Rationale: d.Rationale})
			}
		}
	}
	return out, nil
}

// MilestoneClosing is what the closing of a merged milestone did, read from
// the events: the tag put on the merge commit (nil when the plan has none, or
// the tag is not done) and the branches deleted from the remote.
func MilestoneClosing(events []Event) (tag *contracts.MilestoneTagged, deleted []string, err error) {
	for _, e := range events {
		switch e.Kind {
		case contracts.EventMilestoneTagged:
			var p contracts.MilestoneTagged
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, nil, fmt.Errorf("event %s: %w", e.ID, err)
			}
			tag = &p
		case contracts.EventBranchesDeleted:
			var p contracts.BranchesDeleted
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, nil, fmt.Errorf("event %s: %w", e.ID, err)
			}
			deleted = append(deleted, p.Branches...)
		}
	}
	return tag, deleted, nil
}

// Question is a question of an agent (question.asked) with its answer, once a
// person gave it (question.answered).
type Question struct {
	contracts.QuestionAsked
	NodeID, SessionID string
	Answer            *contracts.QuestionAnswered
}

// Questions lists the questions of the events, oldest first. An answer to a
// question the events do not have is ignored; the first answer stands.
func Questions(events []Event) ([]Question, error) {
	var out []Question
	for _, e := range events {
		switch e.Kind {
		case contracts.EventQuestionAsked:
			q := Question{NodeID: e.NodeID, SessionID: e.SessionID}
			if err := json.Unmarshal(e.Payload, &q.QuestionAsked); err != nil {
				return nil, fmt.Errorf("event %s: %w", e.ID, err)
			}
			out = append(out, q)
		case contracts.EventQuestionAnswered:
			var a contracts.QuestionAnswered
			if err := json.Unmarshal(e.Payload, &a); err != nil {
				return nil, fmt.Errorf("event %s: %w", e.ID, err)
			}
			for i := range out {
				if out[i].QuestionID == a.QuestionID && out[i].Answer == nil {
					out[i].Answer = &a
				}
			}
		}
	}
	return out, nil
}
