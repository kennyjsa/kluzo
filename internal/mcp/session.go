package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/guard"
	"github.com/kennyjsa/kluzo/internal/platform/redact"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// Tool errors (docs/contracts/mcp.md#erros).
const (
	errForbidden     = "forbidden"
	errSessionClosed = "session_closed"
	errUnavailable   = "unavailable"
	errInvalidInput  = "invalid_input"
)

// maxCorrections is how many times a role may correct an invalid result.
const maxCorrections = contracts.MaxResultCorrections

// maxReportedErrors bounds the validation errors sent back to the agent.
const maxReportedErrors = 20

// SessionSpec identifies a session. The agent never says who it is: the
// endpoint does.
type SessionSpec struct {
	ID        string
	Workspace string
	Node      string
	Role      string
	// Tools is the role's mcp: list; only these tools are accepted.
	Tools []string
	// Schema is the JSON Schema of the role's output (kluzo_result input).
	Schema []byte
	// Check is the extra validation the core runs on a result that passed the
	// schema (coverage of criteria, responses and previous findings, ADR 0023).
	// It returns the problems to send back to the agent; nil accepts. Its
	// rejections and the schema's share the single correction (mcp.md).
	Check func(result json.RawMessage) []string
	// Guard judges the tool calls the harness reports to the hook endpoint.
	Guard guard.Policy
	// Code is the index of the workspace's code behind the kluzo_code_* tools;
	// nil when code_map.adapter is none: the tools are then not listed.
	Code ports.CodeMapper
	// Context is what kluzo_context answers; nil does not serve the tool.
	Context *WorkContext
	// Answers lists the answers of people to the questions of the node, read
	// each time kluzo_context is called; nil answers none.
	Answers AnswersFn
	// Changes answers kluzo_changes; nil does not serve the tool.
	Changes ChangesFn
	// Propose stores what kluzo_propose_node proposes; nil does not serve the
	// tool.
	Propose Proposer
	// Ask escalates what kluzo_ask asks; nil does not serve the tool.
	Ask Asker
	// Decide records what kluzo_decision decides; nil does not serve the tool.
	Decide Decider
	// Secrets are values to mask in what the server records, besides the
	// session token and the token shapes redact knows.
	Secrets []string
}

// Outcome is what the session delivered through kluzo_result.
type Outcome struct {
	Accepted bool
	Result   json.RawMessage // the accepted JSON; empty when not accepted
	Errors   []string        // the validation errors of the last invalid call
	Calls    int             // kluzo_result calls made
	// Invalid counts the rejected calls, for the schema and for Check alike:
	// one correction is allowed, so the second ends the step as a failure.
	Invalid int
	// Proposed means a blocking kluzo_propose_node ended the session: the node
	// waits for the decision of a person, with no result delivered.
	Proposed bool
	// Asked means a blocking kluzo_ask ended the session: the node waits for
	// the answer of a person, with no result delivered.
	Asked bool
}

// Session is one agent session's endpoint.
type Session struct {
	spec    SessionSpec
	server  *Server
	schema  *jsonschema.Schema
	handler http.Handler

	mu       sync.Mutex
	redact   *redact.Redactor
	token    string // empty once revoked
	outcome  Outcome
	hooked   map[string]bool // tool_use ids the hook received
	finished bool
	done     chan struct{}
}

func newSession(s *Server, spec SessionSpec) (*Session, error) {
	if spec.Guard.Workdir == "" {
		return nil, errors.New("the guard policy needs the worktree of the session")
	}
	schema, err := compile(spec.Schema)
	if err != nil {
		return nil, fmt.Errorf("output schema of role %s: %w", spec.Role, err)
	}
	token, err := s.newToken()
	if err != nil {
		return nil, err
	}
	sess := &Session{spec: spec, server: s, schema: schema, token: token, done: make(chan struct{}), hooked: map[string]bool{},
		redact: redact.New(append(slices.Clone(spec.Secrets), token)...)}

	srv := sdk.NewServer(&sdk.Implementation{Name: "kluzo", Version: s.version}, nil)
	var inputSchema json.RawMessage = spec.Schema
	srv.AddTool(&sdk.Tool{
		Name:        ToolResult,
		Description: "Deliver the final result of this step. Call it once, with the JSON of the output schema of your role. If it is rejected you may correct it up to " + strconv.Itoa(maxCorrections) + " times.",
		InputSchema: inputSchema,
	}, sess.result)
	if sess.serves(ToolContext) {
		srv.AddTool(&sdk.Tool{Name: ToolContext, Description: "The context of the current work: workspace, node, neighbors, why this attempt or round exists and the budget left.",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false}`)}, sess.contextTool)
	}
	if sess.serves(ToolChanges) {
		srv.AddTool(&sdk.Tool{Name: ToolChanges, Description: "What the milestone integrated since this node's worktree was created, and the nodes running now in the same areas.",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false}`)}, sess.changesTool)
	}
	if sess.proposes() {
		srv.AddTool(&sdk.Tool{Name: ToolPropose, Description: "Propose a gap as a new node, a split of this node or an edge of the plan. Nothing is created before a person approves it. With blocking true this node waits for the decision and the session ends: stop after the call.",
			InputSchema: json.RawMessage(proposeSchema)}, sess.proposeTool)
	}
	if sess.asks() {
		srv.AddTool(&sdk.Tool{Name: ToolAsk, Description: "Escalate a question to a person, for what changes scope, contract or security. With blocking true this node waits for the answer and the session ends: stop after the call. Otherwise the answer comes in the answers of kluzo_context.",
			InputSchema: json.RawMessage(askSchema)}, sess.askTool)
	}
	if sess.serves(ToolDecision) {
		srv.AddTool(&sdk.Tool{Name: ToolDecision, Description: "Record a decision you took under ambiguity, with its rationale. It does not stop the work: keep going.",
			InputSchema: json.RawMessage(decisionSchema)}, sess.decisionTool)
	}
	sess.addCodeTools(srv)
	srv.AddReceivingMiddleware(sess.guard)
	sess.handler = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return sess, nil
}

func compile(schema []byte) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("mem:///output.json", doc); err != nil {
		return nil, err
	}
	return c.Compile("mem:///output.json")
}

// Served returns the tools the session serves: kluzo_result, kluzo_context
// kluzo_changes and kluzo_decision when the role declares them and the session has what they
// answer from, kluzo_propose_node
// when the role declares it and the session can store proposals, and, with a code
// index, the kluzo_code_* tools the role declares.
func (s *Session) Served() []string {
	out := []string{ToolResult}
	if s.serves(ToolContext) {
		out = append(out, ToolContext)
	}
	if s.serves(ToolChanges) {
		out = append(out, ToolChanges)
	}
	if s.proposes() {
		out = append(out, ToolPropose)
	}
	if s.asks() {
		out = append(out, ToolAsk)
	}
	if s.serves(ToolDecision) {
		out = append(out, ToolDecision)
	}
	return append(out, s.codeTools()...)
}

// serves reports whether the role declares tool and the session has what it
// answers from.
func (s *Session) serves(tool string) bool {
	have := map[string]bool{ToolContext: s.spec.Context != nil, ToolChanges: s.spec.Changes != nil, ToolDecision: s.spec.Decide != nil}
	return have[tool] && slices.Contains(s.spec.Tools, tool)
}

// URL is the MCP endpoint of the session.
func (s *Session) URL() string { return s.endpoint("mcp") }

// HookURL is the endpoint of the PreToolUse hook of the session. It takes the
// same token as the MCP one.
func (s *Session) HookURL() string { return s.endpoint("hook") }

func (s *Session) endpoint(name string) string {
	return "http://" + s.server.addr + "/s/" + s.spec.ID + "/" + name
}

// Token is the bearer token of the session.
func (s *Session) Token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// Done is closed when the session has delivered an accepted result, or has
// failed to deliver a valid one.
func (s *Session) Done() <-chan struct{} { return s.done }

// Outcome returns what the session delivered so far.
func (s *Session) Outcome() Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outcome
}

// Accepted returns the result the server accepted through kluzo_result, which
// is how a runtime knows the session succeeded.
func (s *Session) Accepted() (json.RawMessage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outcome.Result, s.outcome.Accepted
}

// Hooked reports whether the hook endpoint received the PreToolUse call with
// this tool_use id, allowed or denied: the runtime checks every tool result
// against it (ports.SessionSpec.Hooked).
func (s *Session) Hooked(toolUseID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return toolUseID != "" && s.hooked[toolUseID]
}

// Close revokes the token and forgets the session, so the same id can be
// opened again when the session is resumed. It is called when the session
// ends, whatever the reason; later requests are refused.
func (s *Session) Close() {
	s.mu.Lock()
	s.token = ""
	s.mu.Unlock()
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	if s.server.sessions[s.spec.ID] == s {
		delete(s.server.sessions, s.spec.ID)
	}
}

// record writes the mcp.call event.
func (s *Session) record(ctx context.Context, tool string, ok bool) {
	s.server.rec.Call(ctx, CallEvent{Session: s.spec.ID, Workspace: s.spec.Workspace, Node: s.spec.Node, Tool: tool, OK: ok})
}

// guard answers a call to any tool the session does not serve: forbidden when the
// role does not declare it, unavailable when it does but this version does not
// serve it yet.
func (s *Session) guard(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		if p, ok := req.GetParams().(*sdk.CallToolParamsRaw); ok && method == "tools/call" && !slices.Contains(s.Served(), p.Name) {
			code := errForbidden
			if slices.Contains(s.spec.Tools, p.Name) && slices.Contains(contracts.MCPTools(), p.Name) {
				code = errUnavailable
			}
			s.record(ctx, p.Name, false)
			return toolError(code, p.Name), nil
		}
		return next(ctx, method, req)
	}
}

func toolError(code, tool string) *sdk.CallToolResult {
	body, _ := json.Marshal(map[string]string{"error": code, "tool": tool})
	return jsonText(string(body), true)
}

// result handles kluzo_result: it validates the output against the schema of
// the role and answers accepted/errors. maxCorrections corrections are
// allowed; after the invalid call that follows them, or after an accepted one,
// the session is closed for results. A refusal carries the expected format.
func (s *Session) result(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	s.mu.Lock()
	if s.finished {
		s.mu.Unlock()
		s.record(ctx, ToolResult, false)
		return toolError(errSessionClosed, ToolResult), nil
	}
	errs := validateWith(s.schema, req.Params.Arguments)
	if len(errs) == 0 && s.spec.Check != nil {
		errs = s.spec.Check(req.Params.Arguments)
	}
	s.outcome.Calls++
	switch {
	case len(errs) == 0:
		s.outcome.Accepted, s.outcome.Errors = true, nil
		s.outcome.Result = bytes.Clone(req.Params.Arguments)
		s.finish()
	default:
		s.outcome.Invalid++
		s.outcome.Errors = errs
		if s.outcome.Invalid > maxCorrections {
			s.finish()
		}
	}
	s.mu.Unlock()

	s.record(ctx, ToolResult, len(errs) == 0)
	reply := map[string]any{"accepted": len(errs) == 0}
	if len(errs) > 0 {
		reply["errors"] = append(slices.Clone(errs), "expected format: "+contracts.ResultFormat)
	}
	body, _ := json.Marshal(reply)
	return jsonText(string(body), false), nil
}

func (s *Session) finish() {
	s.finished = true
	close(s.done)
}

// validateWith returns the validation errors of the arguments against the
// schema, as "$.path: message" lines; empty when valid.
func validateWith(schema *jsonschema.Schema, args json.RawMessage) []string {
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err != nil {
		return []string{"$: not valid JSON: " + err.Error()}
	}
	err = schema.Validate(inst)
	if err == nil {
		return nil
	}
	var ve *jsonschema.ValidationError
	if !errors.As(err, &ve) {
		return []string{"$: " + err.Error()}
	}
	seen := map[string]bool{}
	var out []string
	for _, u := range ve.BasicOutput().Errors {
		if u.Error == nil {
			continue
		}
		line := instancePath(u.InstanceLocation) + ": " + u.Error.String()
		if !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	sort.Strings(out)
	if len(out) > maxReportedErrors {
		out = append(out[:maxReportedErrors], fmt.Sprintf("… %d more errors", len(out)-maxReportedErrors))
	}
	if len(out) == 0 {
		out = []string{"$: " + ve.Error()}
	}
	return out
}

// instancePath turns a JSON pointer ("/findings/0/severity") into
// "$.findings[0].severity".
func instancePath(ptr string) string {
	var b strings.Builder
	b.WriteString("$")
	for _, seg := range strings.Split(strings.TrimPrefix(ptr, "/"), "/") {
		if seg == "" {
			continue
		}
		seg = strings.NewReplacer("~1", "/", "~0", "~").Replace(seg)
		if _, err := strconv.Atoi(seg); err == nil {
			b.WriteString("[" + seg + "]")
		} else {
			b.WriteString("." + seg)
		}
	}
	return b.String()
}
