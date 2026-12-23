package core

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// commentReasons are the words of each trigger in the transition comment.
var commentReasons = map[NodeTrigger]string{
	TriggerDepsSatisfied:     "dependencies integrated",
	TriggerDispatched:        "dispatched",
	TriggerImplementerDone:   "implementer delivered",
	TriggerReviewRejected:    "review requested changes",
	TriggerReviewApproved:    "review approved",
	TriggerGateFailed:        "a gate failed",
	TriggerGatesPassed:       "gates passed",
	TriggerQueueTurn:         "integration started",
	TriggerMerged:            "merged into the milestone",
	TriggerIntegrationFailed: "integration failed",
	TriggerUnblock:           "unblocked",
	TriggerFail:              "failed",
	TriggerCancel:            "cancelled",
	TriggerRetry:             "new attempt",
}

// TransitionComment is the comment posted on the issue for a transition
// (docs/architecture/integrations.md): one short line in English, and for
// blocks and failures a second line with the summary, without logs.
func TransitionComment(from NodeState, to Node, ev NodeEvent, detail string) string {
	reason := commentReasons[ev.Trigger]
	if ev.Trigger == TriggerBlock {
		reason = "blocked: " + string(ev.Reason)
	}
	line := fmt.Sprintf("**Kluzo** · `%s` → `%s` · %s (attempt %d, round %d)", from, to.State, reason, to.Attempt, to.Round)
	if detail = strings.TrimSpace(detail); detail != "" && (to.State == NodeBlocked || to.State == NodeFailed) {
		line += "\n\n" + strings.Join(strings.Fields(detail), " ")
	}
	return line
}

// AnswerMarker starts the comment on the issue that answers a question.
const AnswerMarker = "/kluzo answer"

// ParseAnswer reads a comment that answers a question: it starts with
// AnswerMarker, then the question id, then the answer.
func ParseAnswer(body string) (id, text string, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(body), AnswerMarker)
	if !ok {
		return "", "", false
	}
	rest = strings.TrimSpace(rest)
	id, text = rest, ""
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		id, text = rest[:i], strings.TrimSpace(rest[i:])
	}
	if id == "" || text == "" {
		return "", "", false
	}
	return id, text, true
}

// QuestionComment is the comment posted on the issue for a kluzo_ask
// escalation: the question, why it is asked, the options, the quoted code
// (redacted by the session) and how to answer.
func QuestionComment(q contracts.QuestionAsked) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Kluzo** · question `%s`", q.QuestionID)
	if q.Blocking {
		b.WriteString(" · the node is blocked until it is answered")
	}
	fmt.Fprintf(&b, "\n\n%s\n\n**Why:** %s\n", strings.TrimSpace(q.Question), strings.TrimSpace(q.Why))
	if len(q.Options) > 0 {
		b.WriteString("\n**Options:**\n")
		for i, o := range q.Options {
			fmt.Fprintf(&b, "%d. %s\n", i+1, strings.TrimSpace(o))
		}
	}
	if sn := q.Snippet; sn != nil {
		fence := "```"
		for strings.Contains(sn.Text, fence) {
			fence += "`"
		}
		fmt.Fprintf(&b, "\n**Code:** `%s` lines %d-%d\n\n%s\n%s\n%s\n", sn.File, sn.Start, sn.End, fence, sn.Text, fence)
	}
	fmt.Fprintf(&b, "\n**How to answer:** reply to this issue with a comment that starts with `%s %s` followed by your answer.", AnswerMarker, q.QuestionID)
	return b.String()
}
