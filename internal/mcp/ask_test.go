package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/guard"
)

// questions collects what the session escalates.
type questions struct {
	mu   sync.Mutex
	got  []Question
	fail error
}

func (q *questions) ask(_ context.Context, in Question) (string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return "", q.fail
	}
	q.got = append(q.got, in)
	return "qs_1", nil
}

// worktree is a directory with a Go file of five lines, a secret and a token.
func worktree(t *testing.T) guard.Policy {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"a.go": "line1\nline2\nline3\nline4\nline5\n",
		"b.go": "key := \"ghp_" + strings.Repeat("a", 36) + "\"\n",
		".env": "SECRET=1\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return guard.Policy{Workdir: dir, SecretPaths: []string{".env"}}
}

func (e env) openAsk(t *testing.T, id string, g guard.Policy, ask Asker, tools ...string) *Session {
	t.Helper()
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: id, Workspace: "v1", Node: "42", Role: "reporter", Tools: tools, Schema: schema, Guard: g, Ask: ask})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// AC1: the question is escalated with its why, options and the quoted lines;
// the answer carries the id and state pending.
func TestAskEscalatesTheQuestionWithTheQuotedSnippet(t *testing.T) {
	e, q := newEnv(t), &questions{}
	s := e.openAsk(t, "s1", worktree(t), q.ask, ToolResult, ToolAsk)
	cs, _ := connect(t, s.URL(), s.Token())
	got, isErr := call(t, cs, ToolAsk, map[string]any{"question": "Can a professional see another's agenda?", "why": "The criteria do not say.",
		"options": []string{"No", "Yes"}, "snippet": map[string]any{"file": "a.go", "start": 2, "end": 3}})
	if isErr || got["question_id"] != "qs_1" || got["state"] != contracts.ProposalPending {
		t.Fatalf("answer = %v (isError %v)", got, isErr)
	}
	if len(q.got) != 1 || q.got[0].Why != "The criteria do not say." || len(q.got[0].Options) != 2 || q.got[0].Snippet.Text != "line2\nline3" {
		t.Errorf("escalated %+v", q.got)
	}
}

// AC1: the quoted code is redacted, and what is not quotable is refused.
func TestAskSnippetIsRedactedAndGuarded(t *testing.T) {
	e, q := newEnv(t), &questions{}
	s := e.openAsk(t, "s1", worktree(t), q.ask, ToolResult, ToolAsk)
	cs, _ := connect(t, s.URL(), s.Token())
	if got, isErr := call(t, cs, ToolAsk, map[string]any{"question": "q", "why": "w", "snippet": map[string]any{"file": "b.go", "start": 1, "end": 1}}); isErr {
		t.Fatalf("answer = %v", got)
	}
	if text := q.got[0].Snippet.Text; strings.Contains(text, "ghp_") || !strings.Contains(text, "key :=") {
		t.Errorf("snippet = %q, want the token masked", text)
	}
	for name, sn := range map[string]map[string]any{
		"secret path":  {"file": ".env", "start": 1, "end": 1},
		"outside":      {"file": "../x.go", "start": 1, "end": 1},
		"missing file": {"file": "nope.go", "start": 1, "end": 1},
		"past the end": {"file": "a.go", "start": 4, "end": 9},
		"backwards":    {"file": "a.go", "start": 3, "end": 2},
	} {
		if got, isErr := call(t, cs, ToolAsk, map[string]any{"question": "q", "why": "w", "snippet": sn}); !isErr || got["error"] != errInvalidInput {
			t.Errorf("%s: answer = %v, want invalid_input", name, got)
		}
	}
	if len(q.got) != 1 {
		t.Errorf("%d questions escalated, want only the valid one", len(q.got))
	}
}

// AC2: a blocking question ends the session; a non-blocking one does not.
func TestAskBlockingEndsTheSessionAndNonBlockingDoesNot(t *testing.T) {
	e, q := newEnv(t), &questions{}
	in := map[string]any{"question": "q", "why": "w"}

	s := e.openAsk(t, "open", worktree(t), q.ask, ToolResult, ToolAsk)
	cs, _ := connect(t, s.URL(), s.Token())
	call(t, cs, ToolAsk, in)
	select {
	case <-s.Done():
		t.Fatal("a non-blocking question ended the session")
	default:
	}
	if got, _ := call(t, cs, ToolResult, validReport); got["accepted"] != true {
		t.Errorf("result after a non-blocking question = %v", got)
	}
	if s.Outcome().Asked {
		t.Error("Asked set by a non-blocking question")
	}

	b := e.openAsk(t, "blocking", worktree(t), q.ask, ToolResult, ToolAsk)
	cs, _ = connect(t, b.URL(), b.Token())
	in["blocking"] = true
	call(t, cs, ToolAsk, in)
	select {
	case <-b.Done():
	default:
		t.Fatal("a blocking question did not end the session")
	}
	if o := b.Outcome(); !o.Asked || o.Accepted {
		t.Errorf("outcome = %+v, want asked and not accepted", o)
	}
	for _, tool := range []string{ToolAsk, ToolResult} {
		if got, isErr := call(t, cs, tool, in); !isErr || got["error"] != errSessionClosed {
			t.Errorf("%s after the block = %v, want session_closed", tool, got)
		}
	}
}

// The tool is served only to a role that declares it, with an Asker; invalid
// input and a failing Asker are errors the agent can read.
func TestAskIsServedOnlyWhenDeclaredAndFailuresAreReported(t *testing.T) {
	e, q := newEnv(t), &questions{}
	if got := e.openAsk(t, "a", worktree(t), q.ask, ToolResult).Served(); len(got) != 1 {
		t.Errorf("served %v without declaring kluzo_ask", got)
	}
	if got := e.openAsk(t, "b", worktree(t), nil, ToolResult, ToolAsk).Served(); len(got) != 1 {
		t.Errorf("served %v without an Asker", got)
	}
	s := e.openAsk(t, "c", worktree(t), q.ask, ToolResult, ToolAsk)
	cs, _ := connect(t, s.URL(), s.Token())
	if got, isErr := call(t, cs, ToolAsk, map[string]any{"question": "q"}); !isErr || got["error"] != errInvalidInput {
		t.Errorf("without why = %v, want invalid_input", got)
	}
	q.fail = errors.New("db down")
	if got, isErr := call(t, cs, ToolAsk, map[string]any{"question": "q", "why": "w", "blocking": true}); !isErr || got["error"] != errUnavailable {
		t.Errorf("failing asker = %v, want unavailable", got)
	}
	select {
	case <-s.Done():
		t.Error("a question that was not stored ended the session")
	default:
	}
}
