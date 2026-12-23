package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/guard"
	"github.com/kennyjsa/kluzo/internal/platform/redact"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
)

// counter is a deterministic entropy source: every read returns distinct bytes.
type counter struct {
	mu sync.Mutex
	n  byte
}

func (c *counter) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	for i := range p {
		p[i] = c.n + byte(i)
	}
	return len(p), nil
}

type recorder struct {
	mu     sync.Mutex
	events []CallEvent
	denied []DenyEvent
}

func (r *recorder) Denied(_ context.Context, e DenyEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.denied = append(r.denied, e)
}

func (r *recorder) Call(_ context.Context, e CallEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) all() []CallEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]CallEvent(nil), r.events...)
}

type env struct {
	srv *Server
	rec *recorder
}

func newEnv(t *testing.T) env {
	t.Helper()
	rec := &recorder{}
	srv := New(rec, &counter{}, "test")
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return env{srv, rec}
}

func (e env) open(t *testing.T, id string, tools ...string) *Session {
	t.Helper()
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: id, Workspace: "v1", Node: "42", Role: "reporter", Tools: tools, Schema: schema, Guard: testGuard})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// bearer adds the session token to every request.
type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, url, token string) (*sdk.ClientSession, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	c := sdk.NewClient(&sdk.Implementation{Name: "agent", Version: "1"}, nil)
	cs, err := c.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: bearer{token}}, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err == nil {
		t.Cleanup(func() { _ = cs.Close() })
	}
	return cs, err
}

func call(t *testing.T, cs *sdk.ClientSession, tool string, args any) (map[string]any, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", tool, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	return out, res.IsError
}

var testGuard = guard.Policy{Workdir: "/work/tree", ProtectedPaths: []string{".kluzo/**"}, SecretPaths: []string{".env"}, ContextDirs: []string{"/ws/context"}}

var (
	validReport   = map[string]any{"v": 1, "summary": "done", "markdown": "## Report"}
	invalidReport = map[string]any{"v": 1, "summary": "done"} // markdown is required
)

func TestResultIsValidatedAndAccepted(t *testing.T) {
	e := newEnv(t)
	s := e.open(t, "s1", ToolResult)
	cs, err := connect(t, s.URL(), s.Token())
	if err != nil {
		t.Fatal(err)
	}

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != ToolResult {
		t.Fatalf("tools = %+v, err = %v; v0.1 serves only kluzo_result", tools, err)
	}

	got, isErr := call(t, cs, ToolResult, validReport)
	if isErr || got["accepted"] != true {
		t.Fatalf("reply = %v", got)
	}
	select {
	case <-s.Done():
	default:
		t.Error("Done is not closed after an accepted result")
	}
	out := s.Outcome()
	var result map[string]any
	if err := json.Unmarshal(out.Result, &result); err != nil || !out.Accepted || result["markdown"] != "## Report" || out.Calls != 1 {
		t.Errorf("outcome = %+v", out)
	}

	// One valid call per step.
	if again, isErr := call(t, cs, ToolResult, validReport); !isErr || again["error"] != errSessionClosed {
		t.Errorf("second call = %v (isError %v), want session_closed", again, isErr)
	}
	want := []CallEvent{{"s1", "v1", "42", ToolResult, true}, {"s1", "v1", "42", ToolResult, false}}
	if got := e.rec.all(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("mcp.call events = %v, want %v", got, want)
	}
}

func TestOneCorrectionIsAllowed(t *testing.T) {
	e := newEnv(t)
	s := e.open(t, "s1", ToolResult)
	cs, _ := connect(t, s.URL(), s.Token())

	got, isErr := call(t, cs, ToolResult, invalidReport)
	errs, _ := got["errors"].([]any)
	if isErr || got["accepted"] != false || len(errs) == 0 || !strings.HasPrefix(errs[0].(string), "$") || !strings.Contains(errs[0].(string), "markdown") {
		t.Fatalf("first reply = %v", got)
	}
	select {
	case <-s.Done():
		t.Fatal("the session ended after the first invalid result")
	default:
	}
	if got, _ := call(t, cs, ToolResult, validReport); got["accepted"] != true {
		t.Errorf("correction not accepted: %v", got)
	}
	if out := s.Outcome(); !out.Accepted || out.Calls != 2 {
		t.Errorf("outcome = %+v", out)
	}
}

func TestInvalidResultEndsTheStepOnlyAfterTheCorrectionBudget(t *testing.T) {
	e := newEnv(t)
	s := e.open(t, "s1", ToolResult)
	cs, _ := connect(t, s.URL(), s.Token())

	for i := 0; i < maxCorrections; i++ {
		call(t, cs, ToolResult, invalidReport)
		select {
		case <-s.Done():
			t.Fatalf("the step ended after %d invalid results; %d corrections are allowed", i+1, maxCorrections)
		default:
		}
	}
	got, _ := call(t, cs, ToolResult, map[string]any{"v": 2, "summary": "x", "markdown": "m"})
	if got["accepted"] != false {
		t.Fatalf("reply = %v", got)
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("the step must end after the invalid result that follows the corrections")
	}
	if out := s.Outcome(); out.Accepted || len(out.Errors) == 0 || out.Calls != maxCorrections+1 || len(out.Result) != 0 {
		t.Errorf("outcome = %+v", out)
	}
	if again, isErr := call(t, cs, ToolResult, validReport); !isErr || again["error"] != errSessionClosed {
		t.Errorf("last call = %v", again)
	}
}

func TestErrorsNameThePath(t *testing.T) {
	schema, _ := contracts.OutputSchema("review-result")
	sess, err := newSession(New(&recorder{}, &counter{}, "t"), SessionSpec{ID: "x", Schema: schema, Guard: testGuard})
	if err != nil {
		t.Fatal(err)
	}
	errs := validateWith(sess.schema, []byte(`{"v":1,"summary":"s","criteria":[],"findings":[{"severity":"nope","category":"style","file":"a","line":1,"message":"m"}]}`))
	if len(errs) == 0 || !strings.HasPrefix(errs[0], "$.findings[0].severity: ") {
		t.Errorf("errors = %v", errs)
	}
	if errs := validateWith(sess.schema, []byte(`not json`)); len(errs) != 1 || !strings.HasPrefix(errs[0], "$: not valid JSON") {
		t.Errorf("errors = %v", errs)
	}
}

func TestOnlyTheLocalHostAndTheTokenGetIn(t *testing.T) {
	e := newEnv(t)
	host, _, err := net.SplitHostPort(e.srv.addr)
	if err != nil || host != "127.0.0.1" {
		t.Errorf("listening on %q, want 127.0.0.1", e.srv.addr)
	}
	a, b := e.open(t, "a", ToolResult), e.open(t, "b", ToolResult)
	if a.Token() == b.Token() || a.Token() == "" {
		t.Error("tokens must be distinct and non-empty")
	}
	for name, token := range map[string]string{"no token": "", "wrong token": "nope", "token of another session": b.Token()} {
		if _, err := connect(t, a.URL(), token); err == nil {
			t.Errorf("%s: connection accepted", name)
		}
	}
	if _, err := connect(t, "http://"+e.srv.addr+"/s/missing/mcp", a.Token()); err == nil {
		t.Error("unknown session accepted")
	}

	cs, err := connect(t, a.URL(), a.Token())
	if err != nil {
		t.Fatal(err)
	}
	a.Close() // the session ended: the token is revoked
	if _, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: ToolResult, Arguments: validReport}); err == nil {
		t.Error("a revoked token still works")
	}
	if a.Token() != "" {
		t.Error("token not cleared on Close")
	}
}

func TestToolsOutsideTheRoleAreRefused(t *testing.T) {
	e := newEnv(t)
	s := e.open(t, "s1", ToolResult, "kluzo_changes")
	cs, _ := connect(t, s.URL(), s.Token())

	tests := []struct{ tool, want string }{
		{"kluzo_ask", errForbidden},       // known tool, not declared by the role
		{"kluzo_changes", errUnavailable}, // declared, but not served yet
		{"kluzo_made_up", errForbidden},
	}
	for _, tt := range tests {
		got, isErr := call(t, cs, tt.tool, map[string]any{})
		if !isErr || got["error"] != tt.want {
			t.Errorf("%s: %v (isError %v), want %s", tt.tool, got, isErr, tt.want)
		}
	}
	for _, ev := range e.rec.all() {
		if ev.OK {
			t.Errorf("refused call recorded as ok: %v", ev)
		}
	}
	if len(e.rec.all()) != 3 {
		t.Errorf("events = %v, want one mcp.call per call", e.rec.all())
	}
}

func TestOpenRejectsBadInput(t *testing.T) {
	e := newEnv(t)
	e.open(t, "s1", ToolResult)
	schema, _ := contracts.OutputSchema("report-result")
	if _, err := e.srv.Open(SessionSpec{ID: "s1", Schema: schema, Guard: testGuard}); err == nil {
		t.Error("duplicate session accepted")
	}
	if _, err := e.srv.Open(SessionSpec{ID: "s2", Schema: []byte(`{"type":`), Guard: testGuard}); err == nil {
		t.Error("broken schema accepted")
	}
	if _, err := New(&recorder{}, &counter{}, "t").Open(SessionSpec{ID: "s3", Schema: schema, Guard: testGuard}); err == nil {
		t.Error("Open before Start accepted")
	}
}

func TestCloseFreesTheIDForAResumedSession(t *testing.T) {
	e := newEnv(t)
	s := e.open(t, "s1", ToolResult)
	oldToken := s.Token()
	s.Close()
	again := e.open(t, "s1", ToolResult)
	if again.Token() == oldToken {
		t.Error("a reopened session must get a new token")
	}
	if _, err := connect(t, again.URL(), oldToken); err == nil {
		t.Error("the old token works on the reopened session")
	}
	if _, err := connect(t, again.URL(), again.Token()); err != nil {
		t.Errorf("reopened session refuses its own token: %v", err)
	}
	s.Close() // closing the stale handle must not drop the new session
	if _, err := connect(t, again.URL(), again.Token()); err != nil {
		t.Errorf("stale Close removed the new session: %v", err)
	}
}

// The core's coverage check shares the single correction with the schema.
func TestCoverageAndSchemaShareTheSingleCorrection(t *testing.T) {
	e := newEnv(t)
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: "s1", Workspace: "v1", Node: "42", Role: "reporter", Tools: []string{ToolResult}, Schema: schema, Guard: testGuard,
		Check: func(r json.RawMessage) []string {
			if strings.Contains(string(r), "bad coverage") {
				return []string{"$.criteria: AC2 is missing"}
			}
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := connect(t, s.URL(), s.Token())

	got, _ := call(t, cs, ToolResult, map[string]any{"v": 1, "summary": "bad coverage", "markdown": "m"})
	if got["accepted"] != false || s.Outcome().Invalid != 1 {
		t.Fatalf("coverage rejection = %v, outcome %+v", got, s.Outcome())
	}
	// Schema and coverage failures share the budget: the step ends on the
	// invalid call that follows it.
	for i := 1; i <= maxCorrections; i++ {
		call(t, cs, ToolResult, invalidReport)
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("schema + coverage failures must end the step")
	}
	if out := s.Outcome(); out.Accepted || out.Invalid != maxCorrections+1 {
		t.Errorf("outcome = %+v", out)
	}
}

func TestOpenNeedsTheWorktreeForTheGuard(t *testing.T) {
	e := newEnv(t)
	schema, _ := contracts.OutputSchema("report-result")
	if _, err := e.srv.Open(SessionSpec{ID: "s9", Schema: schema}); err == nil {
		t.Error("a session without a guard policy was opened")
	}
}

// hookCall posts a PreToolUse event to the hook endpoint of the session.
func hookCall(t *testing.T, url, token, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestHookDeniesWhatThePolicyForbids(t *testing.T) {
	e := newEnv(t)
	s := e.open(t, "s1", ToolResult)
	// The body Claude Code 2.1.319 posts (recorded; a subagent adds agent_id and agent_type).
	pre := func(tool, input string) string {
		return `{"session_id":"00000000-0000-4000-8000-000000000001","transcript_path":"/home/user/.claude/projects/-work/00000000-0000-4000-8000-000000000001.jsonl",` +
			`"cwd":"/work","prompt_id":"00000000-0000-4000-8000-000000000002","permission_mode":"dontAsk","agent_id":"agent01","agent_type":"general-purpose",` +
			`"effort":{"level":"medium"},"hook_event_name":"PreToolUse","tool_name":"` + tool + `","tool_input":` + input + `,"tool_use_id":"toolu_1"}`
	}

	code, out := hookCall(t, s.HookURL(), s.Token(), pre("Bash", `{"command":"git push origin HEAD"}`))
	decision, _ := out["hookSpecificOutput"].(map[string]any)
	if code != 200 || decision["permissionDecision"] != "deny" || decision["hookEventName"] != "PreToolUse" || !strings.Contains(decision["permissionDecisionReason"].(string), "git push") {
		t.Fatalf("deny reply = %d %v", code, out)
	}
	if len(e.rec.denied) != 1 {
		t.Fatalf("denials = %+v", e.rec.denied)
	}
	if d := e.rec.denied[0]; d.Session != "s1" || d.Workspace != "v1" || d.Node != "42" || d.Tool != "Bash" || d.Rule != guard.RuleGitWrite || !strings.Contains(d.Input, "git push") {
		t.Errorf("denied event = %+v", d)
	}

	for name, body := range map[string]string{
		"an allowed command":    pre("Bash", `{"command":"go test ./..."}`),
		"a read of source":      pre("Read", `{"file_path":"internal/a.go"}`),
		"the result tool":       pre("mcp__kluzo__kluzo_result", `{}`),
		"another hook event":    `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"git push"}}`,
		"a protected path read": pre("Read", `{"file_path":".kluzo/kluzo.yaml"}`),
		"an unknown tool":       pre("WebFetch", `{"url":"http://x"}`),
	} {
		if code, out := hookCall(t, s.HookURL(), s.Token(), body); code != 200 || len(out) != 0 {
			t.Errorf("%s: %d %v, want an empty answer (no opinion)", name, code, out)
		}
	}
	if code, out := hookCall(t, s.HookURL(), s.Token(), pre("Edit", `{"file_path":".kluzo/kluzo.yaml"}`)); code != 200 || out["hookSpecificOutput"] == nil {
		t.Errorf("protected edit: %d %v", code, out)
	}
	if code, out := hookCall(t, s.HookURL(), s.Token(), pre("Read", `{"file_path":".env"}`)); code != 200 || out["hookSpecificOutput"] == nil {
		t.Errorf("secret read: %d %v", code, out)
	}
	if len(e.rec.denied) != 3 {
		t.Errorf("denials = %d, want 3", len(e.rec.denied))
	}
	// Every PreToolUse call is remembered by id, allowed or denied, for the canary.
	if !s.Hooked("toolu_1") || s.Hooked("toolu_2") || s.Hooked("") {
		t.Errorf("Hooked: toolu_1 %t, toolu_2 %t, empty %t", s.Hooked("toolu_1"), s.Hooked("toolu_2"), s.Hooked(""))
	}
}

func TestHookDeniesWritesToTheContext(t *testing.T) {
	e := newEnv(t)
	s := e.open(t, "s1", ToolResult)
	body := `{"hook_event_name":"PreToolUse","tool_name":"Write","tool_input":{"file_path":"/ws/context/docs/a.md","content":"x"},"tool_use_id":"toolu_1"}`
	code, out := hookCall(t, s.HookURL(), s.Token(), body)
	if code != 200 || out["hookSpecificOutput"] == nil {
		t.Fatalf("reply = %d %v", code, out)
	}
	if len(e.rec.denied) != 1 || e.rec.denied[0].Rule != guard.RuleContextRO {
		t.Errorf("denied = %+v", e.rec.denied)
	}
}

// The input summary of guard.denied goes through redact and is cut to the
// size of a *_summary field before it reaches the Recorder.
func TestHookDenialInputIsRedactedAndCut(t *testing.T) {
	e := newEnv(t)
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: "s1", Workspace: "v1", Node: "42", Role: "reporter", Schema: schema, Guard: testGuard, Secrets: []string{"hunter2-db-password"}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := "git push https://x:hunter2-db-password@example.com HEAD # ghp_" + strings.Repeat("a", 36) + " " + s.Token() + " " + strings.Repeat("z", 400)
	input, _ := json.Marshal(map[string]string{"command": cmd})
	body := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":` + string(input) + `,"tool_use_id":"toolu_1"}`
	if code, out := hookCall(t, s.HookURL(), s.Token(), body); code != 200 || out["hookSpecificOutput"] == nil {
		t.Fatalf("deny reply = %d %v", code, out)
	}
	if len(e.rec.denied) != 1 {
		t.Fatalf("denials = %+v", e.rec.denied)
	}
	got := e.rec.denied[0].Input
	for _, secret := range []string{"hunter2-db-password", "ghp_aaaa", s.Token()} {
		if strings.Contains(got, secret) {
			t.Errorf("input summary leaks %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, redact.Mask) || !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) != contracts.SummaryMax {
		t.Errorf("input summary = %q (%d chars)", got, utf8.RuneCountInString(got))
	}
}

// A request the hook cannot use is an error status, so the harness blocks the tool (onFailure: block).
func TestHookFailsClosed(t *testing.T) {
	e := newEnv(t)
	s := e.open(t, "s1", ToolResult)
	for name, tt := range map[string]struct {
		token, body string
		want        int
	}{
		"no token":    {"", `{"hook_event_name":"PreToolUse"}`, http.StatusUnauthorized},
		"wrong token": {"nope", `{"hook_event_name":"PreToolUse"}`, http.StatusUnauthorized},
		"not JSON":    {s.Token(), `<html>`, http.StatusBadRequest},
		"empty body":  {s.Token(), ``, http.StatusBadRequest},
	} {
		if code, _ := hookCall(t, s.HookURL(), tt.token, tt.body); code != tt.want {
			t.Errorf("%s: status %d, want %d", name, code, tt.want)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, s.HookURL(), nil)
	req.Header.Set("Authorization", "Bearer "+s.Token())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d", resp.StatusCode)
	}
	// The token dies with the session, for the hook as for MCP.
	token := s.Token()
	s.Close()
	if code, _ := hookCall(t, s.HookURL(), token, `{}`); code != http.StatusUnauthorized {
		t.Errorf("after Close: status %d", code)
	}
}

// A node-result whose criterion has no test and no reason passes the schema,
// and is refused by the core check with a message that names the criterion.
func TestResultWithoutTestForACriterionIsRefused(t *testing.T) {
	e := newEnv(t)
	schema, _ := contracts.OutputSchema("node-result")
	check := core.NodeCheck{Criteria: []core.Criterion{{ID: "AC1"}, {ID: "AC2"}}, Files: fakes.Files{"a.go": "x\n"}}
	s, err := e.srv.Open(SessionSpec{ID: "s1", Workspace: "v1", Node: "42", Role: "implementer", Tools: []string{ToolResult}, Schema: schema, Guard: testGuard,
		Check: func(r json.RawMessage) []string {
			problems, err := core.CheckNodeResult(r, check)
			if err != nil {
				t.Error(err)
			}
			return problems
		}})
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := connect(t, s.URL(), s.Token())
	result := func(ac2 map[string]any) map[string]any {
		return map[string]any{"v": 1, "summary": "s", "status": "done", "files_changed": []string{"a.go"}, "tests": map[string]any{"added": 1, "command": "go test"},
			"criteria": []map[string]any{{"id": "AC1", "evidence": []string{"a.go:1"}, "test": "a.TestA"}, ac2}}
	}
	got, _ := call(t, cs, ToolResult, result(map[string]any{"id": "AC2", "evidence": []string{"a.go:1"}}))
	if got["accepted"] != false || !strings.Contains(fmt.Sprint(got["errors"]), "AC2 has no test") {
		t.Fatalf("reply = %v, want a refusal naming AC2", got)
	}
	got, _ = call(t, cs, ToolResult, result(map[string]any{"id": "AC2", "evidence": []string{"a.go:1"}, "test": "none", "reason": "docs only"}))
	if got["accepted"] != true {
		t.Errorf("the corrected result = %v, want it accepted", got)
	}
}

// The two node-results the implementer lost in v0.2-f (#49) and v0.2-g (#56):
// a `rationale` in a gap, and an evidence with only the path of the file.
func TestRefusedNodeResultsCarryTheFormatAndTheThirdCallIsAccepted(t *testing.T) {
	e := newEnv(t)
	schema, _ := contracts.OutputSchema("node-result")
	check := core.NodeCheck{Criteria: []core.Criterion{{ID: "AC1"}}, Files: fakes.Files{"internal/config/config.go": "x\n", "internal/config/config_test.go": "x\n"}}
	s, err := e.srv.Open(SessionSpec{ID: "s1", Workspace: "v0.2-f", Node: "49", Role: "implementer", Tools: []string{ToolResult}, Schema: schema, Guard: testGuard,
		Check: func(r json.RawMessage) []string {
			problems, err := core.CheckNodeResult(r, check)
			if err != nil {
				t.Error(err)
			}
			return problems
		}})
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := connect(t, s.URL(), s.Token())
	result := func(evidence []string, gap map[string]any) map[string]any {
		return map[string]any{"v": 1, "summary": "s", "status": "done", "files_changed": []string{"internal/config/config.go"}, "tests": map[string]any{"added": 1, "command": "make check"},
			"criteria": []map[string]any{{"id": "AC1", "evidence": evidence, "test": "internal/config.TestFallbackModel"}}, "gaps": []map[string]any{gap}}
	}
	goodEvidence := []string{"internal/config/config.go:1", "internal/config/config_test.go:TestFallbackModel"}
	goodGap := map[string]any{"title": "t", "why": "w", "blocking": false}

	refused := func(name string, res map[string]any, want string) {
		t.Helper()
		got, _ := call(t, cs, ToolResult, res)
		reply := fmt.Sprint(got["errors"])
		if got["accepted"] != false || !strings.Contains(reply, want) {
			t.Fatalf("%s: reply = %v, want a refusal mentioning %q", name, got, want)
		}
		for _, need := range []string{"internal/config/config_test.go:TestFallbackModel", "title", "why", "blocking", "path:line"} {
			if !strings.Contains(reply, need) {
				t.Errorf("%s: the refusal does not carry %q: %s", name, need, reply)
			}
		}
	}
	refused("v0.2-f #49", result(goodEvidence, map[string]any{"title": "t", "why": "w", "blocking": false, "rationale": "r"}), "additional properties 'rationale'")
	refused("v0.2-g #56", result([]string{"internal/config/config_test.go"}, goodGap), "is not path:line or path:Name")

	select {
	case <-s.Done():
		t.Fatal("two refusals closed the session")
	default:
	}
	if got, _ := call(t, cs, ToolResult, result(goodEvidence, goodGap)); got["accepted"] != true {
		t.Errorf("the corrected third call = %v", got)
	}
}

// The example the prompt teaches must be a result Kluzo accepts.
func TestNodeResultExampleIsAccepted(t *testing.T) {
	schema, _ := contracts.OutputSchema("node-result")
	sess, err := newSession(New(&recorder{}, &counter{}, "t"), SessionSpec{ID: "x", Schema: schema, Guard: testGuard})
	if err != nil {
		t.Fatal(err)
	}
	example := []byte(contracts.NodeResultExample)
	if errs := validateWith(sess.schema, example); len(errs) != 0 {
		t.Errorf("schema errors: %v", errs)
	}
	files := fakes.Files{"internal/config/config.go": strings.Repeat("x\n", 50), "internal/config/config_test.go": "x\n"}
	problems, err := core.CheckNodeResult(example, core.NodeCheck{Criteria: []core.Criterion{{ID: "AC1"}}, Files: files})
	if err != nil || len(problems) != 0 {
		t.Errorf("check problems: %v, err %v", problems, err)
	}
}

func codeFake() *fakes.CodeMapper {
	return fakes.NewCodeMapper(map[string]fakes.CodeTree{"tip1": {
		Symbols: []ports.Symbol{{Symbol: "agenda.NewSlot", Kind: "func", Path: "internal/agenda/slot.go", Line: 12, Signature: "func NewSlot()"}},
		Callers: map[string][]ports.Ref{"agenda.NewSlot": {{Symbol: "api.Book", Path: "internal/api/book.go", Line: 30}}},
	}})
}

func (e env) openCode(t *testing.T, id string, code ports.CodeMapper, tools ...string) *Session {
	t.Helper()
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: id, Workspace: "v1", Node: "42", Role: "reporter", Tools: tools, Schema: schema, Guard: testGuard, Code: code})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func listed(t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// AC2: the code tools are listed only with an index and when the role declares them.
func TestCodeToolsAreListedOnlyWithAnIndexAndTheRoleDeclaringThem(t *testing.T) {
	e := newEnv(t)
	all := []string{ToolResult, ToolCodeMap, ToolCodeFind, ToolCodeRefs}
	tests := []struct {
		name  string
		code  ports.CodeMapper
		tools []string
		want  []string
	}{
		{"index and role", codeFake(), all, []string{ToolCodeFind, ToolCodeMap, ToolCodeRefs, ToolResult}},
		{"role declares one", codeFake(), []string{ToolResult, ToolCodeFind}, []string{ToolCodeFind, ToolResult}},
		{"no index (adapter none)", nil, all, []string{ToolResult}},
		{"role declares none", codeFake(), []string{ToolResult}, []string{ToolResult}},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := e.openCode(t, fmt.Sprint("s", i), tt.code, tt.tools...)
			cs, _ := connect(t, s.URL(), s.Token())
			got := listed(t, cs)
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("listed %v, want %v", got, tt.want)
			}
			served := s.Served()
			slices.Sort(served)
			if !slices.Equal(served, tt.want) {
				t.Errorf("Served = %v, want %v", served, tt.want)
			}
		})
	}
}

// AC2: answers are untrusted envelopes and every call is journaled.
func TestCodeToolsAnswerInTheUntrustedEnvelopeAndRecordEveryCall(t *testing.T) {
	e := newEnv(t)
	code := codeFake()
	s := e.openCode(t, "s1", code, ToolResult, ToolCodeMap, ToolCodeFind, ToolCodeRefs)
	cs, _ := connect(t, s.URL(), s.Token())

	// The index is still being built.
	if got, isErr := call(t, cs, ToolCodeFind, map[string]any{"query": "Slot"}); !isErr || got["error"] != errUnavailable {
		t.Errorf("before the index: %v (isError %v), want unavailable", got, isErr)
	}
	if err := code.Update(context.Background(), "tip1"); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{ToolCodeFind, map[string]any{"query": "NewSlot", "kind": "func"}, `"path":"internal/agenda/slot.go","line":12`},
		{ToolCodeRefs, map[string]any{"symbol": "agenda.NewSlot", "direction": "callers"}, `"symbol":"api.Book"`},
		{ToolCodeMap, map[string]any{"paths": []string{"internal/agenda/**"}, "max_tokens": 100}, "internal/agenda/slot.go:12 func agenda.NewSlot"},
	} {
		got, isErr := call(t, cs, tt.tool, tt.args)
		text, _ := got["text"].(string)
		if isErr || got["trust"] != "untrusted" || got["source"] != "code_map:"+tt.tool || !strings.Contains(text, tt.want) {
			t.Errorf("%s = %v (isError %v), want an untrusted envelope with %q", tt.tool, got, isErr, tt.want)
		}
	}
	if got, _ := call(t, cs, ToolCodeFind, map[string]any{"query": "Nothing"}); got["text"] != "[]" {
		t.Errorf("empty find = %v, want an empty list", got)
	}
	for _, tt := range []struct {
		tool string
		args map[string]any
	}{
		{ToolCodeFind, map[string]any{}},
		{ToolCodeRefs, map[string]any{"symbol": "agenda.NewSlot", "direction": "sideways"}},
	} {
		if got, isErr := call(t, cs, tt.tool, tt.args); !isErr || got["error"] != errInvalidInput {
			t.Errorf("%s with bad input = %v (isError %v), want invalid_input", tt.tool, got, isErr)
		}
	}

	var ok, failed int
	for _, ev := range e.rec.all() {
		if ev.OK {
			ok++
		} else {
			failed++
		}
	}
	if ok != 4 || failed != 3 || len(e.rec.all()) != 7 {
		t.Errorf("mcp.call events = %v, want 4 ok and 3 failed", e.rec.all())
	}
}

func TestCodeToolsTextIsSanitized(t *testing.T) {
	e := newEnv(t)
	code := fakes.NewCodeMapper(map[string]fakes.CodeTree{"t": {Symbols: []ports.Symbol{{Symbol: "a.B\u202e", Kind: "func", Path: "a.go", Line: 1}}}})
	_ = code.Update(context.Background(), "t")
	s := e.openCode(t, "s1", code, ToolResult, ToolCodeMap)
	cs, _ := connect(t, s.URL(), s.Token())
	got, _ := call(t, cs, ToolCodeMap, map[string]any{})
	if text, _ := got["text"].(string); strings.ContainsRune(text, '\u202e') || !strings.Contains(text, "a.B") {
		t.Errorf("text = %q, want it sanitized", text)
	}
}

func (e env) openContext(t *testing.T, id string, wc *WorkContext, tools ...string) *Session {
	t.Helper()
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: id, Workspace: "v1", Node: "42", Role: "reporter", Tools: tools, Schema: schema, Guard: testGuard, Context: wc})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// AC1, AC2: kluzo_context is listed and served only when the role declares it
// and the session has a context; declared without one it is unavailable.
func TestContextIsListedOnlyForTheRoleDeclaringIt(t *testing.T) {
	e := newEnv(t)
	wc := &WorkContext{}
	tests := []struct {
		name  string
		wc    *WorkContext
		tools []string
		want  []string
	}{
		{"declared", wc, []string{ToolResult, ToolContext}, []string{ToolContext, ToolResult}},
		{"not declared", wc, []string{ToolResult}, []string{ToolResult}},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := e.openContext(t, fmt.Sprint("s", i), tt.wc, tt.tools...)
			cs, _ := connect(t, s.URL(), s.Token())
			got := listed(t, cs)
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("listed %v, want %v", got, tt.want)
			}
		})
	}
	// Not declared: forbidden. Declared without a context: unavailable.
	s := e.openContext(t, "f", wc, ToolResult)
	cs, _ := connect(t, s.URL(), s.Token())
	if got, isErr := call(t, cs, ToolContext, map[string]any{}); !isErr || got["error"] != errForbidden {
		t.Errorf("undeclared = %v, want forbidden", got)
	}
	s = e.openContext(t, "u", nil, ToolResult, ToolContext)
	cs, _ = connect(t, s.URL(), s.Token())
	if got, isErr := call(t, cs, ToolContext, map[string]any{}); !isErr || got["error"] != errUnavailable {
		t.Errorf("without context = %v, want unavailable", got)
	}
}

// AC1, AC3: the answer has the contract fields, external text is in the
// envelope and sanitized, and the call is journaled.
func TestContextAnswersWithTheContractAndTheEnvelope(t *testing.T) {
	e := newEnv(t)
	wc := &WorkContext{
		Workspace: WorkspaceInfo{Milestone: "v2.0", Branch: "milestone/v2.0"},
		Node: NodeInfo{Issue: "#42", Title: Wrap("issue:42", "Title"+string(rune(0x202e))), Body: Wrap("issue:42", "body"),
			Acceptance: []Untrusted{Wrap("plan:42", "AC1: x")}, Attempt: 1},
		Neighbors: Neighbors{BlockedBy: []Neighbor{{Issue: "#41", State: "integrated", Title: Wrap("issue:41", "t")}}},
		Previous:  Previous{TriageNote: &Untrusted{Trust: "untrusted", Source: "triage", Text: "n"}},
		Budget:    BudgetInfo{RemainingUSDMicros: 1_900_000, RemainingMinutes: 22},
	}
	s := e.openContext(t, "s1", wc, ToolResult, ToolContext)
	cs, _ := connect(t, s.URL(), s.Token())
	got, isErr := call(t, cs, ToolContext, map[string]any{})
	if isErr {
		t.Fatalf("kluzo_context failed: %v", got)
	}
	for _, k := range []string{"workspace", "node", "neighbors", "previous", "budget"} {
		if _, ok := got[k]; !ok {
			t.Errorf("answer lacks %q: %v", k, got)
		}
	}
	node := got["node"].(map[string]any)
	title := node["title"].(map[string]any)
	if title["trust"] != "untrusted" || title["source"] != "issue:42" || title["text"] != "Title" {
		t.Errorf("title = %v, want a sanitized untrusted envelope", title)
	}
	if acc := node["acceptance"].([]any); len(acc) != 1 || acc[0].(map[string]any)["trust"] != "untrusted" {
		t.Errorf("acceptance = %v", acc)
	}
	nb := got["neighbors"].(map[string]any)
	if len(nb["blocked_by"].([]any)) != 1 || len(nb["contracts"].([]any)) != 0 || len(nb["dependents"].([]any)) != 0 {
		t.Errorf("neighbors = %v, want empty lists, not null", nb)
	}
	if prev := got["previous"].(map[string]any); len(prev["review_findings"].([]any)) != 0 || prev["triage_note"].(map[string]any)["text"] != "n" {
		t.Errorf("previous = %v", prev)
	}
	if b := got["budget"].(map[string]any); b["remaining_usd_micros"] != float64(1_900_000) || b["remaining_minutes"] != float64(22) {
		t.Errorf("budget = %v", b)
	}
	if evs := e.rec.all(); len(evs) != 1 || evs[0].Tool != ToolContext || !evs[0].OK {
		t.Errorf("events = %v, want one ok mcp.call for kluzo_context", evs)
	}
}

func (e env) openChanges(t *testing.T, fn ChangesFn, tools ...string) *Session {
	t.Helper()
	schema, _ := contracts.OutputSchema("report-result")
	s, err := e.srv.Open(SessionSpec{ID: "c1", Workspace: "v1", Node: "42", Role: "reporter", Tools: tools, Schema: schema, Guard: testGuard, Changes: fn})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// AC1, AC2: kluzo_changes is served when the role declares it and the session
// can compute it; lists are never null, and a failure is unavailable.
func TestChangesIsServedWhenDeclared(t *testing.T) {
	e := newEnv(t)
	fn := func(context.Context) (Changes, error) {
		return Changes{Since: "c0ffee1", Tip: "f00dbab", Integrated: []Integrated{{Issue: "41", Title: "Slots", Summary: Wrap("node-result:41", "ok")}}}, nil
	}
	s := e.openChanges(t, fn, ToolResult)
	if !slices.Equal(s.Served(), []string{ToolResult}) {
		t.Errorf("served = %v without the declaration", s.Served())
	}
	s.Close()
	s = e.openChanges(t, fn, ToolResult, ToolChanges)
	if !slices.Equal(s.Served(), []string{ToolResult, ToolChanges}) {
		t.Errorf("served = %v", s.Served())
	}
	cs, _ := connect(t, s.URL(), s.Token())
	got, isErr := call(t, cs, ToolChanges, map[string]any{})
	if isErr || got["since"] != "c0ffee1" || got["tip"] != "f00dbab" || got["active_in_my_areas"] == nil {
		t.Fatalf("answer = %v", got)
	}
	in := got["integrated"].([]any)[0].(map[string]any)
	if in["files"] == nil || in["symbols"] == nil || in["summary"].(map[string]any)["trust"] != "untrusted" {
		t.Errorf("integrated = %v", in)
	}
	s.Close()
	s = e.openChanges(t, func(context.Context) (Changes, error) { return Changes{}, errors.New("git down") }, ToolResult, ToolChanges)
	cs, _ = connect(t, s.URL(), s.Token())
	if got, isErr := call(t, cs, ToolChanges, map[string]any{}); !isErr || got["error"] != errUnavailable {
		t.Errorf("failure = %v", got)
	}
}
