package store

import (
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// AC1: a question comes out with the answer of the first person to answer it.
func TestQuestionsCarryTheirFirstAnswer(t *testing.T) {
	events := []Event{
		journalEvent(t, contracts.EventQuestionAsked, "n1", "ss_1", contracts.QuestionAsked{QuestionID: "qs_1", Blocking: true, Question: "a?", Why: "w"}),
		journalEvent(t, contracts.EventQuestionAsked, "n1", "ss_1", contracts.QuestionAsked{QuestionID: "qs_2", Question: "b?", Why: "w"}),
		journalEvent(t, contracts.EventQuestionAnswered, "n1", "", contracts.QuestionAnswered{QuestionID: "qs_1", By: "kenny", Answer: "yes"}),
		journalEvent(t, contracts.EventQuestionAnswered, "n1", "", contracts.QuestionAnswered{QuestionID: "qs_1", By: "other", Answer: "no"}),
		journalEvent(t, contracts.EventQuestionAnswered, "n1", "", contracts.QuestionAnswered{QuestionID: "qs_9", By: "kenny", Answer: "lost"}),
	}
	got, err := Questions(events)
	if err != nil {
		t.Fatal(err)
	}
	want := []Question{
		{QuestionAsked: contracts.QuestionAsked{QuestionID: "qs_1", Blocking: true, Question: "a?", Why: "w"}, NodeID: "n1", SessionID: "ss_1",
			Answer: &contracts.QuestionAnswered{QuestionID: "qs_1", By: "kenny", Answer: "yes"}},
		{QuestionAsked: contracts.QuestionAsked{QuestionID: "qs_2", Question: "b?", Why: "w"}, NodeID: "n1", SessionID: "ss_1"},
	}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("questions (-want +got):\n%s", d)
	}
	if _, err := Questions([]Event{{Kind: contracts.EventQuestionAnswered, Payload: json.RawMessage(`{`)}}); err == nil {
		t.Error("a broken payload was accepted")
	}
}
