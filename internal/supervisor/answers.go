package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/mcp"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/store"
)

// DecideAnswer records the answer of a person to a question of an agent
// (kluzo answer): see answer.
func DecideAnswer(ctx context.Context, db *store.DB, gen *ids.Generator, clk clock.Clock, project *config.Project, id, text, by string) error {
	s, err := person(db, gen, clk, project)
	if err != nil {
		return err
	}
	return s.answer(ctx, id, text, by)
}

// answer records question.answered, with who answered. The answer to the
// blocking question the node waits for also takes the node out of blocked
// (question) in the same transaction; the session then resumes with it. The
// answer to any other question waits in the journal for kluzo_context.
func (s *Supervisor) answer(ctx context.Context, id, text, by string) error {
	qs, err := s.questions(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(qs, func(q store.Question) bool { return q.QuestionID == id })
	switch {
	case i < 0:
		return fmt.Errorf("%w: question %s", store.ErrNotFound, id)
	case qs[i].Answer != nil:
		return fmt.Errorf("%w: question %s is answered already", core.ErrInvalidTransition, id)
	}
	n, err := s.node(ctx, qs[i].NodeID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(contracts.QuestionAnswered{QuestionID: id, By: by, Answer: text}) // plain data
	ev := store.Event{Kind: contracts.EventQuestionAnswered, Payload: body}
	if qs[i].Blocking && n.State == core.NodeBlocked && n.BlockedReason == core.BlockedQuestion {
		return s.decideRetrying(ctx, n, core.QuestionAnswered{Answer: core.Answer{QuestionID: id, By: by, Text: text}}, nil, false, ev)
	}
	h, err := s.header()
	if err != nil {
		return err
	}
	ev.Header, ev.NodeID = h, n.ID
	return s.d.DB.Tx(ctx, func(t *store.Tx) error {
		_, err := t.Append(ev)
		return err
	})
}

// questions are the questions of the journal.
func (s *Supervisor) questions(ctx context.Context) ([]store.Question, error) {
	events, err := s.d.DB.Events(ctx, 0, 0)
	if err != nil {
		return nil, err
	}
	return store.Questions(events)
}

// answers is what kluzo_context answers in answers: the answers a person gave
// to the questions of the node, in the untrusted envelope.
func (s *Supervisor) answers(node string) func(context.Context) ([]mcp.AnswerInfo, error) {
	return func(ctx context.Context) ([]mcp.AnswerInfo, error) {
		qs, err := s.questions(ctx)
		if err != nil {
			return nil, err
		}
		var out []mcp.AnswerInfo
		for _, q := range qs {
			if q.NodeID == node && q.Answer != nil {
				source := "answer:" + q.QuestionID
				out = append(out, mcp.AnswerInfo{QuestionID: q.QuestionID, By: q.Answer.By, Answer: mcp.Wrap(source, q.Answer.Answer)})
			}
		}
		return out, nil
	}
}

// pollInterval is how often the tracker is asked: tracker.poll_interval.
func (s *Supervisor) pollInterval() time.Duration {
	if i := s.cfg.Project.Config.Tracker.PollInterval; i != 0 {
		return i
	}
	return defaultPollInterval
}

// watchAnswers reads, at most once per poll interval, the comments of the
// issues with a question that waits for an answer, and records as the answer
// the comment of an operator that starts with the marker (core.ParseAnswer).
// A failure to ask is logged and asked again at the next interval. It reports
// whether it recorded an answer.
func (s *Supervisor) watchAnswers(ctx context.Context) (bool, error) {
	now := s.d.Clock.Now()
	if !s.answersPolled.IsZero() && now.Sub(s.answersPolled) < s.pollInterval() {
		return false, nil
	}
	s.answersPolled = now
	qs, err := s.questions(ctx)
	if err != nil {
		return false, err
	}
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	waiting := map[string][]string{} // issue -> ids of the questions without an answer
	for _, q := range qs {
		if n, err := snap.Node(q.NodeID); err == nil && q.Answer == nil && !n.State.Final() {
			waiting[n.IssueRef] = append(waiting[n.IssueRef], q.QuestionID)
		}
	}
	var recorded bool
	for _, issue := range slices.Sorted(maps.Keys(waiting)) {
		comments, cursor, err := s.d.Tracker.CommentsSince(ctx, issue, s.cursors[issue])
		if err != nil {
			s.d.Log.Warn("could not read the comments of the issue", "issue", issue, "err", err)
			continue
		}
		for _, c := range comments {
			id, text, ok := core.ParseAnswer(c.Body)
			if !ok || !slices.Contains(waiting[issue], id) || !s.operator(c.Author) {
				continue
			}
			if err := s.answer(ctx, id, text, c.Author); err != nil {
				return recorded, err
			}
			recorded = true
		}
		if s.cursors == nil {
			s.cursors = map[string]string{}
		}
		s.cursors[issue] = cursor
	}
	return recorded, nil
}

// operator reports whether login is one of tracker.operators.
func (s *Supervisor) operator(login string) bool {
	return slices.ContainsFunc(s.cfg.Project.Config.Tracker.Operators, func(o string) bool { return strings.EqualFold(o, login) })
}
