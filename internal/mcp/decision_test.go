package mcp

import (
	"context"
	"errors"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// decided collects what the session records.
type decided struct {
	got  []Decision
	fail error
}

func (d *decided) decide(_ context.Context, in Decision) (string, error) {
	if d.fail != nil {
		return "", d.fail
	}
	d.got = append(d.got, in)
	return "dc_1", nil
}

func (e env) openDecide(t *testing.T, id string, d Decider, tools ...string) *Session {
	t.Helper()
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: id, Workspace: "v1", Node: "42", Role: "reporter", Tools: tools, Schema: schema, Guard: worktree(t), Decide: d})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// AC1: the decision is recorded and its id answered, and the session goes on:
// the result is still accepted afterwards.
func TestDecisionRecordsAndDoesNotStopTheSession(t *testing.T) {
	e, d := newEnv(t), &decided{}
	s := e.openDecide(t, "s1", d.decide, ToolResult, ToolDecision)
	cs, _ := connect(t, s.URL(), s.Token())
	got, isErr := call(t, cs, ToolDecision, map[string]any{"title": "UTC in the database", "rationale": "Convert at the edge."})
	if isErr || got["decision_id"] != "dc_1" {
		t.Fatalf("answer = %v (isError %v)", got, isErr)
	}
	if len(d.got) != 1 || d.got[0] != (Decision{Title: "UTC in the database", Rationale: "Convert at the edge."}) {
		t.Errorf("recorded %+v", d.got)
	}
	select {
	case <-s.Done():
		t.Fatal("a decision ended the session")
	default:
	}
	if got, _ := call(t, cs, ToolResult, validReport); got["accepted"] != true {
		t.Errorf("result after a decision = %v", got)
	}
}

// The tool is served only to a role that declares it, with a Decider; invalid
// input and a failing Decider are errors the agent can read.
func TestDecisionIsServedOnlyWhenDeclaredAndFailuresAreReported(t *testing.T) {
	e, d := newEnv(t), &decided{}
	if got := e.openDecide(t, "a", d.decide, ToolResult).Served(); len(got) != 1 {
		t.Errorf("served %v without declaring kluzo_decision", got)
	}
	if got := e.openDecide(t, "b", nil, ToolResult, ToolDecision).Served(); len(got) != 1 {
		t.Errorf("served %v without a Decider", got)
	}
	s := e.openDecide(t, "c", d.decide, ToolResult, ToolDecision)
	cs, _ := connect(t, s.URL(), s.Token())
	if got, isErr := call(t, cs, ToolDecision, map[string]any{"title": "t"}); !isErr || got["error"] != errInvalidInput {
		t.Errorf("without rationale = %v, want invalid_input", got)
	}
	d.fail = errors.New("db down")
	if got, isErr := call(t, cs, ToolDecision, map[string]any{"title": "t", "rationale": "r"}); !isErr || got["error"] != errUnavailable {
		t.Errorf("failing decider = %v, want unavailable", got)
	}
}

// AC2: kluzo_context carries the decisions of the milestone in the envelope,
// and an empty list, not null, when there is none.
func TestContextCarriesTheDecisions(t *testing.T) {
	e := newEnv(t)
	wc := &WorkContext{Decisions: []DecisionInfo{{Issue: "41", Role: "implementer", Title: Wrap("decision:41", "UTC"), Rationale: Wrap("decision:41", "At the edge.")}}}
	s := e.openContext(t, "s1", wc, ToolResult, ToolContext)
	cs, _ := connect(t, s.URL(), s.Token())
	got, _ := call(t, cs, ToolContext, map[string]any{})
	ds, _ := got["decisions"].([]any)
	if len(ds) != 1 || ds[0].(map[string]any)["role"] != "implementer" || ds[0].(map[string]any)["rationale"].(map[string]any)["trust"] != "untrusted" {
		t.Errorf("decisions = %v", got["decisions"])
	}
	s = e.openContext(t, "s2", &WorkContext{}, ToolResult, ToolContext)
	cs, _ = connect(t, s.URL(), s.Token())
	if got, _ := call(t, cs, ToolContext, map[string]any{}); len(got["decisions"].([]any)) != 0 {
		t.Errorf("decisions = %v, want an empty list", got["decisions"])
	}
}
