package opencode

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/platform/text"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// Types of the messages of the stream of the 2.x service.
const (
	typeInit    = "session.init"
	typeMessage = "message"
	typeResult  = "tool.result"
	typeEnd     = "session.end"
)

// line is one message of the stream. Only the fields the adapter reads are
// declared; the raw line is kept in the log.
type line struct {
	Type string `json:"type"`

	// session.init
	Version string   `json:"version"`
	Model   string   `json:"model"`
	Tools   []string `json:"tools"`
	MCPUp   *bool    `json:"mcp_connected"`

	// message: one answer of the model, with its usage and tool calls
	ID    string `json:"id"`
	Text  string `json:"text"`
	Usage struct {
		Input      int64   `json:"input_tokens"`
		Output     int64   `json:"output_tokens"`
		CacheRead  int64   `json:"cache_read_tokens"`
		CacheWrite int64   `json:"cache_write_tokens"`
		CostUSD    float64 `json:"cost_usd"`
	} `json:"usage"`
	ToolCalls []toolCall `json:"tool_calls"`

	// tool.result
	CallID   string `json:"call_id"`
	Output   string `json:"output"`
	IsError  bool   `json:"is_error"`
	ExitCode *int   `json:"exit_code"`

	// session.end
	Status      string `json:"status"` // completed, max_turns, budget, refusal, error
	ErrorStatus int    `json:"error_status"`
	Error       string `json:"error"`
}

type toolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// callInput is what the file and command tools carry in their input.
type callInput struct {
	Path    string `json:"path"`
	Old     string `json:"old"`
	New     string `json:"new"`
	Content string `json:"content"`
	Command string `json:"command"`
}

// ended is what the session.end message said.
type ended struct {
	Status      string
	ErrorStatus int
	Text        string
}

// abort is a reason to stop the session before the service ends it.
type abort struct {
	cause  ports.Cause
	detail string
}

// msgUsage is the usage the stream attached to one model answer.
type msgUsage struct {
	model                                string
	input, output, cacheRead, cacheWrite int64
	costMicros                           int64
}

// pendingTurn is the answer whose turn has not ended: its usage and the tools
// it called, whose results arrive in the next messages.
type pendingTurn struct {
	n     int
	usage msgUsage
	tools []contracts.TurnTool
}

// toolSlot is the tool of a turn that a call id stands for.
type toolSlot struct {
	turn *pendingTurn
	i    int
}

// tracker follows one stream: it normalizes the messages into events and
// watches what must stop the session.
type tracker struct {
	role, harness string
	attempt       int
	round         int
	model         string
	expectedTools []string
	maxTurns      int
	prior         ports.Usage
	redact        func(string) string
	now           func() time.Time
	hooked        func(toolUseID string) bool // the hook endpoint received the call

	toolNames map[string]string
	calledAt  map[string]time.Time
	commands  map[string]string
	messages  map[string]bool
	usage     map[string]msgUsage // answer id -> usage (the last message of an id wins)
	turns     int
	turn      *pendingTurn
	toolAt    map[string]toolSlot
	unknown   map[string]int
	version   string
	end       *ended
}

func newTracker(spec ports.SessionSpec, harness string, expected []string, redact func(string) string, now func() time.Time) *tracker {
	return &tracker{
		role: spec.Role.Name, harness: harness, attempt: spec.Attempt, round: spec.Round, model: spec.Role.Model,
		expectedTools: expected, maxTurns: spec.Role.MaxTurns, prior: spec.PriorUsage, redact: redact, now: now, hooked: spec.Hooked,
		toolNames: map[string]string{}, calledAt: map[string]time.Time{}, commands: map[string]string{}, messages: map[string]bool{},
		usage: map[string]msgUsage{}, toolAt: map[string]toolSlot{}, unknown: map[string]int{},
	}
}

// handle processes one raw message. Lines that are not JSON, and types the
// adapter does not know, only count: they stay in the raw log.
func (t *tracker) handle(raw []byte) ([]ports.Event, *abort) {
	var l line
	if err := json.Unmarshal(raw, &l); err != nil {
		t.unknown["invalid-json"]++
		return nil, nil
	}
	switch l.Type {
	case typeInit:
		return t.init(l)
	case typeMessage:
		return t.message(l)
	case typeResult:
		return t.toolResult(l)
	case typeEnd:
		return t.finish(l), nil
	}
	t.unknown[l.Type]++
	return nil, nil
}

// init verifies the tools and the MCP server of the session before anything
// runs: the list must be exactly the expected one.
func (t *tracker) init(l line) ([]ports.Event, *abort) {
	t.version = l.Version
	started := ports.NewEvent(contracts.EventSessionStarted, contracts.SessionStarted{
		Role: t.role, Harness: t.harness, Model: cmp.Or(l.Model, t.model), Attempt: t.attempt, Round: t.round, HarnessVersion: l.Version,
	})
	got := slices.Compact(slices.Sorted(slices.Values(l.Tools)))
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
	if l.MCPUp != nil && !*l.MCPUp {
		return []ports.Event{started}, &abort{ports.CauseGuard, "the MCP server kluzo failed to connect"}
	}
	return []ports.Event{started}, nil
}

func (t *tracker) message(l line) ([]ports.Event, *abort) {
	var evs []ports.Event
	if l.ID == "" || !t.messages[l.ID] {
		t.messages[l.ID] = true
		t.turns++
		evs = t.flush() // the previous turn ended: its tool results are in
		t.turn = &pendingTurn{n: t.turns}
	}
	if u := l.Usage; u.Input+u.Output+u.CacheRead+u.CacheWrite > 0 || u.CostUSD > 0 {
		mu := msgUsage{model: cmp.Or(l.Model, t.model), input: u.Input, output: u.Output, cacheRead: u.CacheRead, cacheWrite: u.CacheWrite, costMicros: config.USDMicros(u.CostUSD)}
		t.usage[cmp.Or(l.ID, fmt.Sprint(t.turns))] = mu
		t.turn.usage = mu
	}
	if l.Text != "" {
		evs = append(evs, ports.NewEvent(contracts.EventSessionMessage, contracts.SessionMessage{Role: "assistant", Text: t.redact(l.Text)}))
	}
	for _, c := range l.ToolCalls {
		t.toolNames[c.ID] = c.Name
		t.calledAt[c.ID] = t.now()
		t.toolAt[c.ID] = toolSlot{t.turn, len(t.turn.tools)}
		t.turn.tools = append(t.turn.tools, contracts.TurnTool{Name: c.Name})
		evs = append(evs, t.toolCall(c)...)
	}
	if t.maxTurns > 0 && t.turns > t.maxTurns {
		return evs, &abort{ports.CauseMaxTurns, fmt.Sprintf("the session used %d turns, the limit is %d", t.turns, t.maxTurns)}
	}
	return evs, nil
}

// toolCall is tool.call plus the more specific file.edited; a bash call waits
// for its result to become command.run.
func (t *tracker) toolCall(c toolCall) []ports.Event {
	evs := []ports.Event{ports.NewEvent(contracts.EventToolCall, contracts.ToolCall{Tool: c.Name, InputSummary: t.summary(string(c.Input))})}
	var in callInput
	_ = json.Unmarshal(c.Input, &in)
	switch c.Name {
	case "edit":
		evs = append(evs, ports.NewEvent(contracts.EventFileEdited, contracts.FileEdited{Path: in.Path, Added: text.Lines(in.New), Removed: text.Lines(in.Old)}))
	case "write":
		evs = append(evs, ports.NewEvent(contracts.EventFileEdited, contracts.FileEdited{Path: in.Path, Added: text.Lines(in.Content)}))
	case "bash":
		t.commands[c.ID] = t.summary(in.Command)
	}
	return evs
}

func (t *tracker) toolResult(l line) ([]ports.Event, *abort) {
	var ab *abort
	name := t.toolNames[l.CallID]
	// The canary: a tool that ran without the guard hook means the guard is
	// gone (ADR 0024, item 6). The hook endpoint is asked by call id.
	if !t.hooked(l.CallID) {
		ab = &abort{ports.CauseGuard, fmt.Sprintf("tool %s (%s) ran without reaching the guard hook: the guard is not active", name, l.CallID)}
	}
	if slot, ok := t.toolAt[l.CallID]; ok {
		slot.turn.tools[slot.i].Bytes = len(l.Output)
		delete(t.toolAt, l.CallID)
	}
	var took int64
	if at, ok := t.calledAt[l.CallID]; ok {
		took = t.now().Sub(at).Milliseconds()
		delete(t.calledAt, l.CallID)
	}
	var evs []ports.Event
	if cmd, ok := t.commands[l.CallID]; ok {
		evs = append(evs, ports.NewEvent(contracts.EventCommandRun, contracts.CommandRun{Command: cmd, DurationMS: took, ExitCode: l.ExitCode}))
		delete(t.commands, l.CallID)
	}
	evs = append(evs, ports.NewEvent(contracts.EventToolResult, contracts.ToolResult{Tool: name, OK: !l.IsError, OutputSummary: t.summary(l.Output), DurationMS: took}))
	return evs, ab
}

// flush ends the pending turn: one turn event, none when there is no turn.
func (t *tracker) flush() []ports.Event {
	p := t.turn
	if p == nil {
		return nil
	}
	t.turn = nil
	tools := p.tools
	if tools == nil {
		tools = []contracts.TurnTool{}
	}
	return []ports.Event{ports.NewEvent(contracts.EventTurn, contracts.Turn{
		N: p.n, InputTokens: p.usage.input, CacheReadTokens: p.usage.cacheRead, CacheCreationTokens: p.usage.cacheWrite,
		OutputTokens: p.usage.output, Tools: tools,
	})}
}

// sessionUsage is what the answers of the stream used, with the cost the
// service reported for each.
func (t *tracker) sessionUsage() ports.Usage {
	u := ports.Usage{Turns: int64(t.turns), Models: []contracts.ModelUsage{}}
	per := map[string]*contracts.ModelUsage{}
	for _, m := range t.usage {
		u.InputTokens += m.input
		u.OutputTokens += m.output
		u.CacheReadTokens += m.cacheRead
		u.CacheCreationTokens += m.cacheWrite
		u.CostUSD += m.costMicros
		mu := per[m.model]
		if mu == nil {
			mu = &contracts.ModelUsage{Model: m.model}
			per[m.model] = mu
		}
		mu.InputTokens += m.input
		mu.OutputTokens += m.output
		mu.CacheReadTokens += m.cacheRead
		mu.CacheCreationTokens += m.cacheWrite
		mu.CostUSDMicros += m.costMicros
	}
	for _, mu := range per {
		u.Models = append(u.Models, *mu)
	}
	slices.SortFunc(u.Models, func(a, b contracts.ModelUsage) int { return strings.Compare(a.Model, b.Model) })
	return u
}

// finish reads the session.end message and emits the cost of the session.
func (t *tracker) finish(l line) []ports.Event {
	evs := t.flush()
	t.end = &ended{Status: l.Status, ErrorStatus: l.ErrorStatus, Text: l.Error}
	u := t.sessionUsage()
	return append(evs, ports.NewEvent(contracts.EventCost, contracts.Cost{
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheReadTokens: u.CacheReadTokens,
		CacheCreationTokens: u.CacheCreationTokens, Turns: u.Turns, CostUSDMicros: u.CostUSD, Models: u.Models,
	}))
}

// summary redacts and cuts a text to the size of a *_summary field.
func (t *tracker) summary(s string) string {
	return text.Clip(t.redact(s), contracts.SummaryMax, text.Ellipsis)
}
