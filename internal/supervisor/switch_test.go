package supervisor_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
)

// withFallback gives the implementer role a fallback model.
func withFallback(t *testing.T, repo string) {
	t.Helper()
	path := filepath.Join(repo, ".kluzo", "roles", "implementer.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Replace(string(raw), "tools: [read, edit, bash, test]", "fallback:\n  model: opus\ntools: [read, edit, bash, test]", 1)
	if out == string(raw) {
		t.Fatal("implementer.md has no tools line to anchor the fallback")
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *env) untilRunning() {
	e.t.Helper()
	e.stepUntil("the node runs", func() bool { return e.nodeState(e.node) == core.NodeRunning }, nil)
}

// switch_model moves the implementer to its fallback model for the rest of the
// attempt: the session runs on it, the journal records the switch, and the
// next attempt goes back to the role's own model.
func TestSwitchModelUsesTheFallbackUntilTheAttemptEnds(t *testing.T) {
	e := newEnvWith(t, envOpts{prepare: func(repo string) { withFallback(t, repo) }},
		impl(implemented()), rev(reviewed(true, nil)))
	e.untilRunning()
	if err := e.sup.SwitchModel(context.Background(), e.node, core.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	e.drain()

	calls := e.runtime.Calls()
	if len(calls) != 2 || calls[0].model != "opus" || calls[1].model != "sonnet" {
		t.Fatalf("models of the sessions = %+v", calls)
	}
	evs := e.events(contracts.EventModelSwitched)
	if len(evs) != 1 || !strings.Contains(string(evs[0].Payload), `"from":"sonnet"`) || !strings.Contains(string(evs[0].Payload), `"to":"opus"`) {
		t.Fatalf("model.switched = %+v", evs)
	}
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
		t.Errorf("node = %s", n.State)
	}
}

// Without a fallback model the node blocks, and says why.
func TestSwitchModelWithoutFallbackBlocks(t *testing.T) {
	e := newEnv(t, impl(implemented()))
	e.untilRunning()
	if err := e.sup.SwitchModel(context.Background(), e.node, core.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	n, r := e.nodeRow()
	if n.State != core.NodeBlocked || n.BlockedReason != core.BlockedTriage || n.BlockedDetail != "sem modelo reserva" || r.Switched != nil {
		t.Fatalf("node %+v, run %+v", n, r)
	}
	if len(e.events(contracts.EventModelSwitched)) != 0 {
		t.Error("a switch was journaled")
	}
}
