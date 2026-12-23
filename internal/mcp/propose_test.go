package mcp

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// proposals collects what the session stores.
type proposals struct {
	mu   sync.Mutex
	got  []Proposal
	fail error
}

func (p *proposals) propose(_ context.Context, in Proposal) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return "", p.fail
	}
	p.got = append(p.got, in)
	return "pp_1", nil
}

func (p *proposals) all() []Proposal {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.got)
}

func (e env) openPropose(t *testing.T, id string, store Proposer, tools ...string) *Session {
	t.Helper()
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: id, Workspace: "v1", Node: "42", Role: "reporter", Tools: tools, Schema: schema, Guard: testGuard, Propose: store})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// AC1: the three kinds are accepted and answer with the id and state pending.
func TestProposeAcceptsTheThreeKinds(t *testing.T) {
	for _, tt := range []struct {
		name string
		in   map[string]any
	}{
		{"new_node", map[string]any{"kind": "new_node", "title": "Idempotency in the webhook", "why": "Redeliveries create duplicate payments.", "areas": []string{"payments"}, "blocking": false}},
		{"split", map[string]any{"kind": "split", "title": "Too big", "why": "Two concerns.", "subtasks_as_nodes": []any{map[string]any{"title": "a"}, map[string]any{"title": "b", "why": "c"}}}},
		{"edge", map[string]any{"kind": "edge", "why": "It needs the contract.", "from": "10", "to": "11", "edge_kind": "contract"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, store := newEnv(t), &proposals{}
			s := e.openPropose(t, "s1", store.propose, ToolResult, ToolPropose)
			cs, _ := connect(t, s.URL(), s.Token())
			got, isErr := call(t, cs, ToolPropose, tt.in)
			if isErr || got["proposal_id"] != "pp_1" || got["state"] != contracts.ProposalPending {
				t.Fatalf("answer = %v (isError %v)", got, isErr)
			}
			if p := store.all(); len(p) != 1 || p[0].Kind != tt.name {
				t.Errorf("stored %+v", p)
			}
		})
	}
}

// AC2: a non-blocking proposal lets the session go on; a blocking one ends it.
func TestProposeBlockingEndsTheSessionAndNonBlockingDoesNot(t *testing.T) {
	in := map[string]any{"kind": "new_node", "title": "t", "why": "w"}
	e, store := newEnv(t), &proposals{}

	s := e.openPropose(t, "open", store.propose, ToolResult, ToolPropose)
	cs, _ := connect(t, s.URL(), s.Token())
	call(t, cs, ToolPropose, in)
	select {
	case <-s.Done():
		t.Fatal("a non-blocking proposal ended the session")
	default:
	}
	if got, _ := call(t, cs, ToolResult, validReport); got["accepted"] != true {
		t.Errorf("result after a non-blocking proposal = %v", got)
	}
	if s.Outcome().Proposed {
		t.Error("Proposed set by a non-blocking proposal")
	}

	b := e.openPropose(t, "blocking", store.propose, ToolResult, ToolPropose)
	cs, _ = connect(t, b.URL(), b.Token())
	in["blocking"] = true
	if got, isErr := call(t, cs, ToolPropose, in); isErr || got["state"] != contracts.ProposalPending {
		t.Fatalf("blocking answer = %v (isError %v)", got, isErr)
	}
	select {
	case <-b.Done():
	default:
		t.Fatal("a blocking proposal did not end the session")
	}
	if o := b.Outcome(); !o.Proposed || o.Accepted {
		t.Errorf("outcome = %+v, want proposed and not accepted", o)
	}
	for _, tool := range []string{ToolPropose, ToolResult} {
		if got, isErr := call(t, cs, tool, in); !isErr || got["error"] != errSessionClosed {
			t.Errorf("%s after the block = %v, want session_closed", tool, got)
		}
	}
}

// AC4: input outside the schema is invalid_input and stores nothing.
func TestProposeInvalidInputIsRefused(t *testing.T) {
	e, store := newEnv(t), &proposals{}
	s := e.openPropose(t, "s1", store.propose, ToolResult, ToolPropose)
	cs, _ := connect(t, s.URL(), s.Token())
	sub := []any{map[string]any{"title": "a"}}
	for name, in := range map[string]map[string]any{
		"empty":                   {},
		"unknown kind":            {"kind": "merge", "why": "w"},
		"new_node without title":  {"kind": "new_node", "why": "w"},
		"new_node without why":    {"kind": "new_node", "title": "t"},
		"new_node with an edge":   {"kind": "new_node", "title": "t", "why": "w", "from": "1"},
		"split without subtasks":  {"kind": "split", "title": "t", "why": "w"},
		"split empty subtasks":    {"kind": "split", "title": "t", "why": "w", "subtasks_as_nodes": []any{}},
		"split subtask no title":  {"kind": "split", "title": "t", "why": "w", "subtasks_as_nodes": []any{map[string]any{}}},
		"split with an edge kind": {"kind": "split", "title": "t", "why": "w", "subtasks_as_nodes": sub, "edge_kind": "blocks"},
		"edge without to":         {"kind": "edge", "why": "w", "from": "1", "edge_kind": "blocks"},
		"edge bad kind":           {"kind": "edge", "why": "w", "from": "1", "to": "2", "edge_kind": "friends"},
		"edge with a title":       {"kind": "edge", "why": "w", "from": "1", "to": "2", "edge_kind": "blocks", "title": "t"},
		"blocking not a boolean":  {"kind": "new_node", "title": "t", "why": "w", "blocking": "yes"},
		"unknown field":           {"kind": "new_node", "title": "t", "why": "w", "extra": 1},
	} {
		got, isErr := call(t, cs, ToolPropose, in)
		if !isErr || got["error"] != errInvalidInput || got["tool"] != ToolPropose || got["errors"] == nil {
			t.Errorf("%s: %v (isError %v), want invalid_input with the errors", name, got, isErr)
		}
	}
	if p := store.all(); len(p) != 0 {
		t.Errorf("stored %+v from invalid input", p)
	}
	select {
	case <-s.Done():
		t.Error("invalid input ended the session")
	default:
	}
}

// The tool is served only to a role that declares it, with a place to store.
func TestProposeIsServedOnlyWhenDeclaredAndStorable(t *testing.T) {
	e, store := newEnv(t), &proposals{}
	in := map[string]any{"kind": "new_node", "title": "t", "why": "w"}
	for _, tt := range []struct {
		name  string
		store Proposer
		tools []string
		want  string
		list  []string
	}{
		{"declared", store.propose, []string{ToolResult, ToolPropose}, "", []string{ToolPropose, ToolResult}},
		{"not declared", store.propose, []string{ToolResult}, errForbidden, []string{ToolResult}},
		{"no store", nil, []string{ToolResult, ToolPropose}, errUnavailable, []string{ToolResult}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := e.openPropose(t, tt.name, tt.store, tt.tools...)
			cs, _ := connect(t, s.URL(), s.Token())
			got := listed(t, cs)
			slices.Sort(got)
			if !slices.Equal(got, tt.list) {
				t.Errorf("listed %v, want %v", got, tt.list)
			}
			if tt.want == "" {
				return
			}
			if got, isErr := call(t, cs, ToolPropose, in); !isErr || got["error"] != tt.want {
				t.Errorf("call = %v, want %s", got, tt.want)
			}
		})
	}
}

// A store that fails is unavailable, and a blocking proposal that was not
// stored does not end the session.
func TestProposeStoreFailureIsUnavailable(t *testing.T) {
	e, store := newEnv(t), &proposals{fail: errors.New("disk full")}
	s := e.openPropose(t, "s1", store.propose, ToolResult, ToolPropose)
	cs, _ := connect(t, s.URL(), s.Token())
	got, isErr := call(t, cs, ToolPropose, map[string]any{"kind": "new_node", "title": "t", "why": "w", "blocking": true})
	if !isErr || got["error"] != errUnavailable {
		t.Errorf("answer = %v, want unavailable", got)
	}
	select {
	case <-s.Done():
		t.Error("a proposal that was not stored ended the session")
	default:
	}
}
