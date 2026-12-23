package fakes_test

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/contracttest"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
)

// The fakes pass the same suite as the real adapters.
func TestFakesPassTheContract(t *testing.T) {
	tracker := fakes.NewTracker(clock.NewManual(time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)))
	scm := fakes.NewSCM("main")
	ci := fakes.NewCI()
	env := contracttest.Env{
		Tracker: tracker, SCM: scm, CI: ci,
		Prefix:     "t" + strconv.Itoa(1),
		Milestone:  tracker.AddMilestone("v0.1", "first milestone"),
		BaseBranch: "main",
		Commit: func(t *testing.T, branch string) string {
			t.Helper()
			sha, err := scm.Commit(branch)
			if err != nil {
				t.Fatal(err)
			}
			return sha
		},
		Merge: func(t *testing.T, prRef string) {
			t.Helper()
			if err := scm.Merge(prRef); err != nil {
				t.Fatal(err)
			}
		},
		Report: func(_ *testing.T, sha string, run ports.CheckRun) { ci.Report(sha, run) },
	}
	t.Run("tracker", func(t *testing.T) { contracttest.RunTracker(t, env) })
	t.Run("scm", func(t *testing.T) { contracttest.RunSCM(t, env) })
	t.Run("ci", func(t *testing.T) { contracttest.RunCI(t, env) })
}

func TestRuntimeContract(t *testing.T) {
	var n int
	contracttest.RunRuntime(t, contracttest.RuntimeEnv{
		Runtime: fakes.NewRuntime(),
		Spec: func(_ *testing.T, s contracttest.Scenario) ports.SessionSpec {
			n++
			env := map[string]string{}
			switch s {
			case contracttest.Hang:
				env[fakes.ScenarioEnv] = fakes.ScenarioHang
			case contracttest.Crash:
				env[fakes.ScenarioEnv] = fakes.ScenarioCrash
			}
			return ports.SessionSpec{SessionID: fmt.Sprintf("ss_%d", n), Role: ports.RoleConfig{Name: "implementer"}, Env: env,
				Segments: ports.SegmentHashes{Protocol: "p", Role: "r", Rules: "k"}}
		},
	})
}

func TestFilesContract(t *testing.T) {
	contracttest.RunFiles(t, func(_ *testing.T, files map[string]string) ports.Files { return fakes.Files(files) })
}

func TestCodeMapperContract(t *testing.T) {
	known := ports.Symbol{Symbol: "agenda.NewSlot", Kind: "func", Path: "internal/agenda/slot.go", Line: 12, Signature: "func NewSlot(at time.Time) Slot"}
	caller := ports.Ref{Symbol: "api.Book", Path: "internal/api/book.go", Line: 30}
	tree := fakes.CodeTree{
		Symbols: []ports.Symbol{known, {Symbol: "api.Book", Kind: "func", Path: caller.Path, Line: 28}},
		Callers: map[string][]ports.Ref{known.Symbol: {caller}},
		Callees: map[string][]ports.Ref{caller.Symbol: {{Symbol: known.Symbol, Path: known.Path, Line: known.Line}}},
	}
	contracttest.RunCodeMapper(t, contracttest.CodeMapperEnv{
		Mapper: fakes.NewCodeMapper(map[string]fakes.CodeTree{"abc123": tree}),
		Tip:    "abc123", Known: known, Caller: caller,
	})
}
