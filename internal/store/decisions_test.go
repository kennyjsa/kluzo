package store

import (
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

func journalEvent(t *testing.T, kind, node, session string, payload any) Event {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return Event{Kind: kind, NodeID: node, SessionID: session, Payload: b}
}

// AC2, AC3: the decisions of kluzo_decision and those of the kluzo_result of a
// session come out in one format, in journal order; one that comes by both
// ways, or twice, counts once.
func TestDecisionsMergeBothSources(t *testing.T) {
	result := json.RawMessage(`{"v":1,"decisions":[{"title":"UTC","rationale":"Convert at the edge."},{"title":"Slots","rationale":"15 minutes."}]}`)
	events := []Event{
		journalEvent(t, contracts.EventSessionStarted, "n1", "ss_1", contracts.SessionStarted{Role: "implementer"}),
		journalEvent(t, contracts.EventDecisionRecorded, "n1", "ss_1", contracts.DecisionRecorded{DecisionID: "dc_1", Author: "implementer", Title: "UTC", Rationale: "Convert at the edge."}),
		journalEvent(t, contracts.EventNodeTransition, "n1", "", contracts.NodeTransition{From: "running", To: "in_review"}),
		journalEvent(t, contracts.EventSessionFinished, "n1", "ss_1", contracts.SessionFinished{State: "finished", Result: result}),
		journalEvent(t, contracts.EventSessionFinished, "n2", "ss_9", contracts.SessionFinished{State: "failed"}),
		journalEvent(t, contracts.EventDecisionRecorded, "n2", "ss_2", contracts.DecisionRecorded{DecisionID: "dc_2", Author: "reviewer", Title: "UTC", Rationale: "Convert at the edge."}),
	}
	got, err := Decisions(events)
	if err != nil {
		t.Fatal(err)
	}
	want := []Decision{
		{NodeID: "n1", Role: "implementer", Title: "UTC", Rationale: "Convert at the edge."},
		{NodeID: "n1", Role: "implementer", Title: "Slots", Rationale: "15 minutes."},
		{NodeID: "n2", Role: "reviewer", Title: "UTC", Rationale: "Convert at the edge."},
	}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("decisions (-want +got):\n%s", d)
	}
}

func TestDecisionsRejectsBrokenPayload(t *testing.T) {
	if _, err := Decisions([]Event{{Kind: contracts.EventDecisionRecorded, Payload: json.RawMessage(`{`)}}); err == nil {
		t.Error("a broken payload was accepted")
	}
}
