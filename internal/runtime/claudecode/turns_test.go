package claudecode

import (
	"fmt"
	"strings"
	"testing"
	"time"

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
