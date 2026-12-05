package claudecode

import (
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// The duration is measured by the injected clock between the tool_use line
// and the tool_result line; the exit code comes from the result of the harness.
func TestToolDurationAndExitCode(t *testing.T) {
	use := `{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test"}}]}}`
	res := func(content string) string {
		return `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"` + content + `"}]}}`
	}
	tests := map[string]struct {
		result   string
		wantExit *int
	}{
		"exit code reported": {res("Exit code 2\\nFAIL"), new(int)},
		"no exit code":       {res("FAIL"), nil},
	}
	*tests["exit code reported"].wantExit = 2
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			clk := clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			tr := newTracker(ports.SessionSpec{Hooked: func(string) bool { return true }}, Name, nil, nil, func(s string) string { return s }, clk.Now)
			tr.handle([]byte(use))
			clk.Advance(1500 * time.Millisecond)
			evs, _ := tr.handle([]byte(tt.result))
			if got := kinds(evs); len(got) != 2 || got[0] != "command.run" || got[1] != "tool.result" {
				t.Fatalf("events = %v", got)
			}
			cr := payload[contracts.CommandRun](t, evs[0])
			if cr.DurationMS != 1500 || cr.Command != "go test" || (cr.ExitCode == nil) != (tt.wantExit == nil) || (cr.ExitCode != nil && *cr.ExitCode != *tt.wantExit) {
				t.Errorf("command.run = %+v", cr)
			}
			if tr := payload[contracts.ToolResult](t, evs[1]); tr.DurationMS != 1500 {
				t.Errorf("tool.result = %+v", tr)
			}
		})
	}
}
