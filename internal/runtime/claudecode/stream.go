package claudecode

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/platform/text"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// userTextMax bounds the text of a user message echoed in the stream.
const userTextMax = 2000

// line is one message of the stream-json output. Only the fields the adapter
// reads are declared; the raw line is kept in the log.
type line struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`

	// system/init
	Model          string   `json:"model"`
	PermissionMode string   `json:"permissionMode"`
	Tools          []string `json:"tools"`
	MCPServers     []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers"`
	Version string `json:"claude_code_version"`

	// system/hook_started and hook_response, reported by
	// --include-hook-events. They do not carry the tool_use id: the tool is
	// in hook_name ("PreToolUse:Read").
	HookEvent string `json:"hook_event"`
	HookName  string `json:"hook_name"`

	// assistant and user
	Message *struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage struct {
			Input      int64 `json:"input_tokens"`
			Output     int64 `json:"output_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`

	// result
	IsError        bool    `json:"is_error"`
	TerminalReason string  `json:"terminal_reason"`
	StopReason     string  `json:"stop_reason"`
	APIErrorStatus *int    `json:"api_error_status"`
	NumTurns       int     `json:"num_turns"`
	TotalCostUSD   float64 `json:"total_cost_usd"`
	ModelUsage     map[string]struct {
		InputTokens         int64   `json:"inputTokens"`
		OutputTokens        int64   `json:"outputTokens"`
		CacheReadTokens     int64   `json:"cacheReadInputTokens"`
		CacheCreationTokens int64   `json:"cacheCreationInputTokens"`
		CostUSD             float64 `json:"costUSD"`
	} `json:"modelUsage"`
	Result string   `json:"result"`
	Errors []string `json:"errors"`
}

// exitCode matches the line the harness puts first in the output of a Bash
// call that exited with a non-zero status.
var exitCode = regexp.MustCompile(`^Exit code (\d+)`)

// block is an element of a message's content.
type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// ended is what the result message said.
type ended struct {
	Subtype        string
	IsError        bool
	TerminalReason string
	StopReason     string
	APIStatus      int
	Turns          int
	Cumulative     ports.Usage // summed over every resume of the conversation
	Session        ports.Usage // this session: Cumulative minus the prior usage
	Text           string
}

// abort is a reason to stop the session before the harness ends it.
type abort struct {
	cause  ports.Cause
	detail string
}

// tracker follows one stream: it normalizes the messages into events and
// watches what must stop the session (ADR 0024, items 5, 7, 8).
type tracker struct {
	role, harness string
	attempt       int
	round         int
	expectedTools []string
	argv          []string // the frozen command line, for the manifest
	maxTurns      int
	prior         ports.Usage // what the conversation used before this session
	redact        func(string) string
	now           func() time.Time            // the injected clock of the adapter
	hooked        func(toolUseID string) bool // the hook endpoint received the call

	hooks     map[string]int       // tool -> PreToolUse hook events not yet matched to a tool_result (diagnosis only)
	toolNames map[string]string    // tool_use id -> tool
	calledAt  map[string]time.Time // tool_use id -> when its line arrived
	commands  map[string]string    // tool_use id -> the command of a Bash call, until its result
	messages  map[string]bool      // assistant message ids already counted
	usage     map[string]msgUsage  // assistant message id -> its usage (the last line of the message wins)
	turns     int
	turn      *pendingTurn        // the assistant message whose turn has not ended
	toolAt    map[string]toolSlot // tool_use id -> where its response size goes
	unknown   map[string]int
	version   string
	end       *ended
}

func newTracker(spec ports.SessionSpec, harness string, expected, argv []string, redact func(string) string, now func() time.Time) *tracker {
	return &tracker{
		role: spec.Role.Name, harness: harness, attempt: spec.Attempt, round: spec.Round,
		expectedTools: expected, argv: argv, maxTurns: spec.Role.MaxTurns, prior: spec.PriorUsage, redact: redact, now: now, hooked: spec.Hooked,
		hooks: map[string]int{}, toolNames: map[string]string{}, calledAt: map[string]time.Time{}, commands: map[string]string{}, messages: map[string]bool{}, toolAt: map[string]toolSlot{}, usage: map[string]msgUsage{}, unknown: map[string]int{},
	}
}

func event(kind string, payload any) ports.Event {
	b, _ := json.Marshal(payload)
	return ports.Event{Kind: kind, Payload: b}
}

// handle processes one raw line. Lines that are not JSON, and types the
// adapter does not know, only count: they stay in the raw log.
func (t *tracker) handle(raw []byte) ([]ports.Event, *abort) {
	var l line
	if err := json.Unmarshal(raw, &l); err != nil {
		t.unknown["invalid-json"]++
		return nil, nil
	}
	switch l.Type {
	case "system":
		switch {
		case l.Subtype == "init":
			return t.init(l)
		case l.Subtype == "hook_started" && l.HookEvent == "PreToolUse":
			if tool, ok := strings.CutPrefix(l.HookName, "PreToolUse:"); ok {
				t.hooks[tool]++
			} else {
				t.unknown["system/hook_started"]++
			}
		case l.Subtype == "hook_response":
			// the answer of the guard is in the tool_result that follows
		default:
			t.unknown["system/"+l.Subtype]++
		}
	case "assistant":
		return t.assistant(l)
	case "user":
		return t.user(l)
	case "result":
		return t.result(l), nil
	default:
		t.unknown[l.Type]++
	}
	return nil, nil
}

// initAlias renames the tools the init message lists under another name than
// the tool_use blocks use: init says Task, the call is Agent.
var initAlias = map[string]string{"Task": "Agent"}

// init verifies the tools and the MCP server of the session before anything
// runs: the list must be exactly the expected one (ADR 0024, item 5).
func (t *tracker) init(l line) ([]ports.Event, *abort) {
	t.version = l.Version
	started := event(contracts.EventSessionStarted, contracts.SessionStarted{
		Role: t.role, Harness: t.harness, Model: l.Model, Attempt: t.attempt, Round: t.round,
		HarnessVersion: l.Version, PermissionMode: l.PermissionMode, Argv: t.argv,
	})
	got := make([]string, len(l.Tools))
	for i, name := range l.Tools {
		got[i] = cmp.Or(initAlias[name], name)
	}
	slices.Sort(got)
	got = slices.Compact(got)
	if !slices.Equal(got, t.expectedTools) {
		var extra, missing []string
		for _, g := range got {
			if !slices.Contains(t.expectedTools, g) {
				extra = append(extra, g)
			}
		}
		for _, e := range t.expectedTools {
			if !slices.Contains(got, e) {
				missing = append(missing, e)
			}
		}
		return []ports.Event{started}, &abort{ports.CauseGuard, fmt.Sprintf("the tools of the session are not the expected ones: unexpected %v, missing %v", extra, missing)}
	}
	for _, s := range l.MCPServers {
		if s.Name == "kluzo" && s.Status == "failed" {
			return []ports.Event{started}, &abort{ports.CauseGuard, "the MCP server kluzo failed to connect"}
		}
	}
	return []ports.Event{started}, nil
}

func (t *tracker) assistant(l line) ([]ports.Event, *abort) {
	if l.Message == nil {
		return nil, nil
	}
	var evs []ports.Event
	// One API response can arrive as several lines with the same message id.
	if id := l.Message.ID; id == "" || !t.messages[id] {
		t.messages[id] = true
		t.turns++
		evs = t.flush() // the previous turn ended: its tool results are in
		t.turn = &pendingTurn{n: t.turns}
	}
	if u := l.Message.Usage; u.Input+u.Output+u.CacheRead+u.CacheWrite > 0 {
		mu := msgUsage{model: l.Message.Model, input: u.Input, output: u.Output, cacheRead: u.CacheRead, cacheWrite: u.CacheWrite}
		t.usage[cmp.Or(l.Message.ID, strconv.Itoa(t.turns))] = mu
		t.turn.usage = mu
	}
	for _, b := range blocks(l.Message.Content) {
		switch b.Type {
		case "text":
			evs = append(evs, event(contracts.EventSessionMessage, contracts.SessionMessage{Role: "assistant", Text: t.redact(b.Text)}))
		case "tool_use":
			t.toolNames[b.ID] = b.Name
			t.calledAt[b.ID] = t.now()
			t.toolAt[b.ID] = toolSlot{t.turn, len(t.turn.tools)}
			t.turn.tools = append(t.turn.tools, contracts.TurnTool{Name: b.Name})
			evs = append(evs, t.toolCall(b)...)
		case "thinking", "redacted_thinking":
			// reasoning is not a session event
		default:
			t.unknown["assistant/"+b.Type]++
		}
	}
	if t.maxTurns > 0 && t.turns > t.maxTurns {
		return evs, &abort{ports.CauseMaxTurns, fmt.Sprintf("the session used %d turns, the limit is %d", t.turns, t.maxTurns)}
	}
	return evs, nil
}

// toolCall is tool.call plus the more specific file.edited or command.run.
func (t *tracker) toolCall(b block) []ports.Event {
	evs := []ports.Event{event(contracts.EventToolCall, contracts.ToolCall{Tool: b.Name, InputSummary: t.summary(string(b.Input))})}
	var in struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		OldString    string `json:"old_string"`
		NewString    string `json:"new_string"`
		Content      string `json:"content"`
		NewSource    string `json:"new_source"`
		Command      string `json:"command"`
	}
	_ = json.Unmarshal(b.Input, &in)
	switch b.Name {
	case "Edit":
		evs = append(evs, event(contracts.EventFileEdited, contracts.FileEdited{Path: in.FilePath, Added: lines(in.NewString), Removed: lines(in.OldString)}))
	case "Write":
		evs = append(evs, event(contracts.EventFileEdited, contracts.FileEdited{Path: in.FilePath, Added: lines(in.Content)}))
	case "NotebookEdit":
		evs = append(evs, event(contracts.EventFileEdited, contracts.FileEdited{Path: in.NotebookPath, Added: lines(in.NewSource)}))
	case "Bash":
		t.commands[b.ID] = t.summary(in.Command) // command.run waits for the result: it carries the duration and the exit code
	}
	return evs
}

func (t *tracker) user(l line) ([]ports.Event, *abort) {
	if l.Message == nil {
		return nil, nil
	}
	var msg string
	if json.Unmarshal(l.Message.Content, &msg) == nil { // a plain string: a user message
		return []ports.Event{event(contracts.EventSessionMessage, contracts.SessionMessage{Role: "user", Text: text.Clip(t.redact(msg), userTextMax, text.Ellipsis)})}, nil
	}
	var evs []ports.Event
	var ab *abort
	for _, b := range blocks(l.Message.Content) {
		switch b.Type {
		case "tool_result":
			// The canary: a tool that ran without the guard hook means the
			// settings were ignored, and the guard is gone (ADR 0024, item 6).
			// The hook endpoint is asked by tool_use id. The hook events of
			// the stream name the tool, not the call (and those of a
			// subagent can come before its tool_use line), so they are only
			// matched by name, for the diagnosis.
			name := t.toolNames[b.ToolUseID]
			byName := t.hooks[name] > 0
			if byName {
				t.hooks[name]--
			}
			out := resultText(b.Content)
			if slot, ok := t.toolAt[b.ToolUseID]; ok {
				slot.turn.tools[slot.i].Bytes = len(out)
				delete(t.toolAt, b.ToolUseID)
			}
			switch hooked := t.hooked(b.ToolUseID); {
			case !hooked && b.IsError && strings.HasPrefix(out, "<tool_use_error>"):
				// Refused by the harness itself (input validation, unknown
				// tool) before the hooks run: the tool did not run.
				t.unknown["system/hook-skipped-invalid"]++
			case !hooked && ab == nil:
				ab = &abort{ports.CauseGuard, fmt.Sprintf("tool %s (%s) ran without reaching the guard hook (a stream hook event for it: %t): the guard is not active", name, b.ToolUseID, byName)}
			case hooked && !byName:
				t.unknown["system/hook_started-missing"]++ // the endpoint saw the call, the stream did not report it
			}
			var took int64
			if at, ok := t.calledAt[b.ToolUseID]; ok {
				took = t.now().Sub(at).Milliseconds()
				delete(t.calledAt, b.ToolUseID)
			}
			if cmd, ok := t.commands[b.ToolUseID]; ok {
				run := contracts.CommandRun{Command: cmd, DurationMS: took}
				if m := exitCode.FindStringSubmatch(out); m != nil {
					if n, err := strconv.Atoi(m[1]); err == nil {
						run.ExitCode = &n
					}
				}
				evs = append(evs, event(contracts.EventCommandRun, run))
				delete(t.commands, b.ToolUseID)
			}
			evs = append(evs, event(contracts.EventToolResult, contracts.ToolResult{
				Tool: t.toolNames[b.ToolUseID], OK: !b.IsError, OutputSummary: t.summary(out), DurationMS: took,
			}))
		case "text":
			evs = append(evs, event(contracts.EventSessionMessage, contracts.SessionMessage{Role: "user", Text: text.Clip(t.redact(b.Text), userTextMax, text.Ellipsis)}))
		default:
			t.unknown["user/"+b.Type]++
		}
	}
	return evs, ab
}

// result reads the result message. total_cost_usd and modelUsage are summed
// over every resume of the harness conversation (subagents included), so what
// this session used is the difference to the prior usage of the spec.
func (t *tracker) result(l line) []ports.Event {
	evs := t.flush()
	total := ports.Usage{Turns: int64(l.NumTurns)}
	var cost float64
	for model, u := range l.ModelUsage {
		total.InputTokens += u.InputTokens
		total.OutputTokens += u.OutputTokens
		total.CacheReadTokens += u.CacheReadTokens
		total.CacheCreationTokens += u.CacheCreationTokens
		cost += u.CostUSD
		total.Models = append(total.Models, contracts.ModelUsage{
			Model: model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheReadTokens: u.CacheReadTokens,
			CacheCreationTokens: u.CacheCreationTokens, CostUSDMicros: config.USDMicros(u.CostUSD),
		})
	}
	slices.SortFunc(total.Models, func(a, b contracts.ModelUsage) int { return strings.Compare(a.Model, b.Model) })
	if len(l.ModelUsage) == 0 {
		cost = l.TotalCostUSD
	}
	total.CostUSD = config.USDMicros(cost)
	if total.CostUSD < t.prior.CostUSD || total.InputTokens < t.prior.InputTokens || total.OutputTokens < t.prior.OutputTokens {
		t.unknown["usage/prior-exceeds-total"]++ // a wrong prior: the session counts zero, and the log says why
	}
	session := total.Minus(t.prior)
	e := &ended{
		Subtype: l.Subtype, IsError: l.IsError, TerminalReason: l.TerminalReason, StopReason: l.StopReason,
		Turns: l.NumTurns, Cumulative: total, Session: session, Text: l.Result,
	}
	if len(l.Errors) > 0 {
		e.Text = strings.Join(l.Errors, "; ") // what went wrong beats the generic text
	}
	if l.APIErrorStatus != nil {
		e.APIStatus = *l.APIErrorStatus
	}
	t.end = e
	for _, n := range t.hooks {
		if n > 0 {
			t.unknown["system/hook_started-unmatched"] += n // hook events no tool_result took (diagnosis only)
		}
	}
	return append(evs, event(contracts.EventCost, contracts.Cost{
		InputTokens: session.InputTokens, OutputTokens: session.OutputTokens, CacheReadTokens: session.CacheReadTokens,
		CacheCreationTokens: session.CacheCreationTokens, Turns: session.Turns, CostUSDMicros: session.CostUSD, Models: session.Models,
	}))
}

// summary redacts and cuts a text to the size of a *_summary field.
func (t *tracker) summary(s string) string {
	return text.Clip(t.redact(s), contracts.SummaryMax, text.Ellipsis)
}

func blocks(raw json.RawMessage) []block {
	var bs []block
	_ = json.Unmarshal(raw, &bs)
	return bs
}

// resultText is the text of a tool_result, whose content is a string or a list
// of text blocks.
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []string
	for _, b := range blocks(raw) {
		parts = append(parts, b.Text)
	}
	return strings.Join(parts, "\n")
}

func lines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}
