package app

import (
	"reflect"
	"testing"

	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// The report sets the harnesses side by side: a node that failed on opencode
// and was retried on claude-code shows both (AC4).
func TestByHarness(t *testing.T) {
	sessions := []store.SessionRow{
		{ID: "ss_1", Harness: "opencode", State: ports.StateFailed, Turns: 12, CostUSDMicros: 0},
		{ID: "ss_2", Harness: "claude-code", State: ports.StateFinished, Turns: 7, CostUSDMicros: 1_500_000},
		{ID: "ss_3", Harness: "opencode", State: ports.StateFinished, Turns: 5, CostUSDMicros: 12_300},
		{ID: "ss_4", Harness: "opencode", State: "running", Turns: 1},
	}
	want := []ReportHarness{
		{Key: "claude-code", Sessions: 1, Finished: 1, Turns: 7, CostUSD: 1.5},
		{Key: "opencode", Sessions: 3, Finished: 1, Failed: 1, Turns: 18, CostUSD: 0.0123},
	}
	if got := byHarness(sessions); !reflect.DeepEqual(got, want) {
		t.Errorf("byHarness = %+v, want %+v", got, want)
	}
	if got := byHarness(nil); got == nil || len(got) != 0 {
		t.Errorf("no sessions: %#v, want an empty list", got)
	}
}
