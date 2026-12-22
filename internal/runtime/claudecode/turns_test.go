package claudecode

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// replay feeds recorded stream lines to a tracker and classifies the end.
func replay(prior ports.Usage, stream []string) ports.Result {
	tr := newTracker(ports.SessionSpec{PriorUsage: prior}, Name, nil, nil, func(s string) string { return s }, clock.NewManual(time.Time{}).Now)
	for _, ln := range stream {
		tr.handle([]byte(ln))
	}
	return classify(outcome{end: tr.end, t: tr})
}

func assistantLines(n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf(`{"type":"assistant","message":{"id":"msg_%d","role":"assistant","content":[{"type":"text","text":"x"}]}}`, i))
	}
	return out
}

func resultLine(turns int, cost string) string {
	return fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"num_turns":%d,"result":"done","total_cost_usd":%s,"modelUsage":{"m":{"inputTokens":10,"outputTokens":5,"costUSD":%s}}}`, turns, cost, cost)
}

func TestSessionTurns(t *testing.T) {
	prior := ports.Usage{Turns: 10, InputTokens: 5, OutputTokens: 2, CostUSD: 100_000}
	tests := []struct {
		name       string
		prior      ports.Usage
		stream     []string
		wantSess   int64
		wantCumul  int64
		wantCostUS int64
		cause      ports.Cause
	}{
		{name: "no final event", stream: assistantLines(7), wantSess: 7, wantCumul: 7},
		{name: "resumed, num_turns of the last segment only", prior: prior,
			stream: append(assistantLines(6), resultLine(1, "0.3")), wantSess: 6, wantCumul: 16, wantCostUS: 200_000, cause: ports.CauseNoResult},
		{name: "resumed, num_turns cumulative", prior: prior,
			stream: append(assistantLines(4), resultLine(14, "0.3")), wantSess: 4, wantCumul: 14, wantCostUS: 200_000, cause: ports.CauseNoResult},
		{name: "no_result", stream: append(assistantLines(5), resultLine(1, "0.3")), wantSess: 5, wantCumul: 5, wantCostUS: 300_000, cause: ports.CauseNoResult},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := replay(tt.prior, tt.stream)
			if res.Session.Turns != tt.wantSess || res.Cumulative.Turns != tt.wantCumul || res.Turns != int(tt.wantSess) {
				t.Errorf("turns = session %d, cumulative %d, result %d; want %d, %d", res.Session.Turns, res.Cumulative.Turns, res.Turns, tt.wantSess, tt.wantCumul)
			}
			if res.Session.CostUSD != tt.wantCostUS {
				t.Errorf("session cost = %d, want %d", res.Session.CostUSD, tt.wantCostUS)
			}
			if tt.cause != "" && res.Cause != tt.cause {
				t.Errorf("cause = %q, want %q (%s)", res.Cause, tt.cause, strings.TrimSpace(res.Detail))
			}
		})
	}
}

func usageLine(id, model string, in, out, read, write int) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"id":%q,"model":%q,"role":"assistant","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`, id, model, in, out, read, write)
}

// A session stopped before the result message was paid for all the same: the
// usage of its assistant messages is priced, and carried into the cumulative.
func TestCostWithoutResult(t *testing.T) {
	stream := []string{
		usageLine("m1", "claude-sonnet-5-5", 1000, 100, 0, 0),
		usageLine("m1", "claude-sonnet-5-5", 1000, 2000, 500_000, 100_000), // the last line of a message wins
		usageLine("m2", "claude-haiku-5-5", 1_000_000, 0, 0, 0),
	}
	prior := ports.Usage{Turns: 2, InputTokens: 7, CostUSD: 50_000, Models: []contracts.ModelUsage{{Model: "claude-haiku-5-5", InputTokens: 7, CostUSDMicros: 50_000}}}
	res := replay(prior, stream)
	// sonnet: 1000*3 + 2000*15 + 500000*0.3 + 100000*3.75 = 558000 -> 0.558; haiku: 1.0
	if res.CostUSD != 1_558_000 || res.Session.CostUSD != 1_558_000 {
		t.Errorf("cost = %d / %d, want 1558000", res.CostUSD, res.Session.CostUSD)
	}
	if res.Session.InputTokens != 1_001_000 || res.Session.OutputTokens != 2000 || res.Session.Turns != 2 {
		t.Errorf("session = %+v", res.Session)
	}
	c := res.Cumulative
	if c.CostUSD != 1_608_000 || c.Turns != 4 || c.InputTokens != 1_001_007 || len(c.Models) != 2 || c.Models[0].CostUSDMicros != 1_050_000 {
		t.Errorf("cumulative = %+v", c)
	}
	if again := replay(c, nil); !reflect.DeepEqual(again.Cumulative.Models, c.Models) || again.CostUSD != 0 {
		t.Errorf("an empty resume changed the cumulative: %+v", again)
	}
}

// turnsOf feeds a stream to a tracker and returns the turn events, flushing
// the last turn as the session does when the stream ends without a result.
func turnsOf(t *testing.T, stream []string) []contracts.Turn {
	t.Helper()
	tr := newTracker(ports.SessionSpec{Hooked: func(string) bool { return true }}, Name, nil, nil, func(s string) string { return s }, clock.NewManual(time.Time{}).Now)
	var evs []ports.Event
	for _, ln := range stream {
		got, _ := tr.handle([]byte(ln))
		evs = append(evs, got...)
	}
	evs = append(evs, tr.flush()...)
	var out []contracts.Turn
	for _, ev := range find(evs, contracts.EventTurn) {
		out = append(out, payload[contracts.Turn](t, ev))
	}
	return out
}

// AC1: one turn event per assistant message, with its usage (the last line of
// a message wins) and the tools it called with the size of their responses.
func TestTurnEvents(t *testing.T) {
	got := turnsOf(t, []string{
		`{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":3,"output_tokens":1,"cache_read_input_tokens":100,"cache_creation_input_tokens":20},"content":[{"type":"tool_use","id":"t1","name":"Read","input":{}}]}}`,
		`{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":3,"output_tokens":9,"cache_read_input_tokens":100,"cache_creation_input_tokens":20},"content":[{"type":"tool_use","id":"t2","name":"Grep","input":{}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"hello"},{"type":"tool_result","tool_use_id":"t2","content":[{"type":"text","text":"ab"},{"type":"text","text":"cd"}]}]}}`,
		`{"type":"assistant","message":{"id":"m2","usage":{"input_tokens":5,"output_tokens":2,"cache_read_input_tokens":140,"cache_creation_input_tokens":0},"content":[{"type":"text","text":"done"}]}}`,
	})
	want := []contracts.Turn{
		{N: 1, InputTokens: 3, OutputTokens: 9, CacheReadTokens: 100, CacheCreationTokens: 20, Tools: []contracts.TurnTool{{Name: "Read", Bytes: 5}, {Name: "Grep", Bytes: 5}}},
		{N: 2, InputTokens: 5, OutputTokens: 2, CacheReadTokens: 140, Tools: []contracts.TurnTool{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("turns = %+v\nwant %+v", got, want)
	}
}

// AC1, AC5: the turns of a recorded stream of the harness.
func TestRecordedTurns(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "recorded", "success_kluzo_result.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	got := turnsOf(t, strings.Split(strings.TrimSpace(string(raw)), "\n"))
	if len(got) != 3 {
		t.Fatalf("turns = %+v", got)
	}
	for i, tn := range got {
		if tn.N != i+1 || tn.Context() == 0 {
			t.Errorf("turn %d = %+v", i, tn)
		}
	}
	for _, tool := range got[0].Tools {
		if tool.Name == "" || tool.Bytes == 0 {
			t.Errorf("tool of the first turn = %+v", tool)
		}
	}
}
