package supervisor_test

import (
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// A session that ends on max_turns is decided by the table: a new session
// first, then the fallback model; each decision is journaled with its rule.
func TestTriageRetriesThenSwitchesModel(t *testing.T) {
	failing := func(detail string) step {
		return step{role: core.RoleImplementer, cause: ports.CauseMaxTurns, detail: detail}
	}
	e := newEnvWith(t, envOpts{prepare: func(repo string) { withFallback(t, repo) }},
		failing("one"), failing("two"), impl(implemented()), rev(reviewed(true, nil)))
	e.drain()

	calls := e.runtime.Calls()
	if len(calls) != 4 || calls[0].model != "sonnet" || calls[1].model != "sonnet" || calls[2].model != "opus" {
		t.Fatalf("models of the sessions = %+v", calls)
	}
	var rules []string
	for _, ev := range e.events(contracts.EventTriageDecided) {
		rules = append(rules, string(ev.Payload))
	}
	if len(rules) != 2 || !strings.Contains(rules[0], `"rule":"max-turns-retry"`) || !strings.Contains(rules[1], `"rule":"max-turns-switch"`) ||
		!strings.Contains(rules[1], `"action":"switch_model"`) || !strings.Contains(rules[1], `"cause":"max_turns"`) {
		t.Fatalf("triage.decided = %v", rules)
	}
	if len(e.events(contracts.EventModelSwitched)) != 1 {
		t.Error("the switch was not journaled once")
	}
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
		t.Errorf("node = %s", n.State)
	}
}

// A node the table gives to a person never holds a node that does not depend
// on it (F14): the other one is dispatched and integrates.
func TestTriageBlockedNodeDoesNotHoldAnIndependentNode(t *testing.T) {
	e := newEnv(t, step{role: core.RoleImplementer, cause: ports.CauseGuard}, impl(implemented()), rev(reviewed(true, nil)))
	other := e.addNode("Settings", "ui")
	e.drain()

	if n, _ := e.nodeRow(); n.State != core.NodeBlocked || n.BlockedReason != core.BlockedTriage || !strings.Contains(n.BlockedDetail, "triage rule block") {
		t.Fatalf("the first node = %+v", n)
	}
	if s := e.nodeState(other); s != core.NodeIntegrated {
		t.Errorf("the independent node is %s", s)
	}
}
