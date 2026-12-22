package supervisor_test

import (
	"os"
	"path/filepath"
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
	e := newEnv(t, step{role: core.RoleImplementer, cause: ports.CauseGuard}, verdict("escalate", map[string]any{"question": "who decides?"}), impl(implemented()), rev(reviewed(true, nil)))
	other := e.addNode("Settings", "ui")
	e.drain()

	if n, _ := e.nodeRow(); n.State != core.NodeBlocked || n.BlockedReason != core.BlockedTriage || !strings.Contains(n.BlockedDetail, "who decides?") {
		t.Fatalf("the first node = %+v", n)
	}
	if s := e.nodeState(other); s != core.NodeIntegrated {
		t.Errorf("the independent node is %s", s)
	}
}

// With the built-in table and the triage role, a refusal (no specific rule
// covers it) opens the triage session instead of blocking; without the role
// the node blocks on the built-in block rule.
func TestTriageSessionRunsUnderBuiltInTable(t *testing.T) {
	e := newEnv(t, refused(), verdict("retry", map[string]any{}), impl(implemented()), rev(reviewed(true, nil)))
	e.drain()

	calls := e.runtime.Calls()
	if len(calls) != 4 || calls[1].role != contracts.TriageRole {
		t.Fatalf("sessions = %+v", calls)
	}
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
		t.Errorf("node = %s", n.State)
	}
}

// ambiguous gives the project a table that covers only transient runtime
// failures, so a refusal matches no rule, and a fallback model.
func ambiguous(t *testing.T, repo string) {
	t.Helper()
	withFallback(t, repo)
	path := filepath.Join(repo, ".kluzo", "kluzo.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	table := "\ntriage:\n  rules:\n    - name: runtime\n      match: {cause: runtime}\n      action: retry\n      max: 1\n"
	if err := os.WriteFile(path, append(raw, table...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func refused() step { return step{role: core.RoleImplementer, cause: ports.CauseRefusal} }

func verdict(action string, params map[string]any) step {
	return step{role: contracts.TriageRole, results: []any{map[string]any{"v": 1, "summary": "check agenda.go:1", "reason": "out_of_turns", "action": action, "params": params}}}
}

func ambiguousEnv(t *testing.T, steps ...step) *env {
	return newEnvWith(t, envOpts{prepare: func(repo string) { ambiguous(t, repo) }}, steps...)
}

// A failure no rule covers opens one session of the triage role, with the
// history of the node; retry runs the implementer again with the note, and
// switch_model runs it on the fallback.
func TestTriageSessionRetryAndSwitchModel(t *testing.T) {
	for _, action := range []string{"retry", "switch_model"} {
		t.Run(action, func(t *testing.T) {
			e := ambiguousEnv(t, refused(), verdict(action, map[string]any{}), impl(implemented()), rev(reviewed(true, nil)))
			e.drain()

			calls := e.runtime.Calls()
			if len(calls) != 4 || calls[1].role != contracts.TriageRole || calls[2].role != core.RoleImplementer {
				t.Fatalf("sessions = %+v", calls)
			}
			if !strings.Contains(calls[1].prompt, "## History of the node") || !strings.Contains(calls[1].prompt, "cause refusal") || !strings.Contains(calls[1].prompt, "Create the agenda endpoints.") {
				t.Errorf("the triage prompt has no history:\n%s", calls[1].prompt)
			}
			if !strings.Contains(calls[2].prompt, "### Triage note") || !strings.Contains(calls[2].prompt, "check agenda.go:1") {
				t.Errorf("the implementer did not get the note:\n%s", calls[2].prompt)
			}
			if got := calls[2].model; (action == "switch_model") != (got == "opus") {
				t.Errorf("implementer model = %s after %s", got, action)
			}
			evs := e.events(contracts.EventTriageDecided)
			if len(evs) != 1 || !strings.Contains(string(evs[0].Payload), `"rule":"triage"`) || !strings.Contains(string(evs[0].Payload), `"action":"`+action+`"`) {
				t.Errorf("triage.decided = %v", evs)
			}
			if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
				t.Errorf("node = %s", n.State)
			}
		})
	}
}

// escalate blocks the node, with the question in the notification and in the
// comment on the issue.
func TestTriageSessionEscalate(t *testing.T) {
	e := ambiguousEnv(t, refused(), verdict("escalate", map[string]any{"question": "may agenda.go change the API?"}))
	e.drain()

	if n, _ := e.nodeRow(); n.State != core.NodeBlocked || n.BlockedReason != core.BlockedTriage || !strings.Contains(n.BlockedDetail, "may agenda.go change the API?") {
		t.Fatalf("node = %+v", n)
	}
	var notified bool
	for _, m := range e.notifier.Sent() {
		notified = notified || strings.Contains(m.Body, "may agenda.go change the API?")
	}
	var commented bool
	for _, c := range e.comments() {
		commented = commented || strings.Contains(c, "may agenda.go change the API?")
	}
	if !notified || !commented {
		t.Errorf("question notified %v, commented %v", notified, commented)
	}
}

// switch_harness and split are not accepted: the session is told once, and a
// second invalid answer blocks the node for a person.
func TestTriageSessionRefusesActionsOfLaterVersions(t *testing.T) {
	for action, params := range map[string]map[string]any{
		"switch_harness": {"harness": "opencode"},
		"split":          {"subtasks_as_nodes": []any{}},
	} {
		t.Run(action, func(t *testing.T) {
			bad := verdict(action, params)
			bad.results = append(bad.results, bad.results[0])
			e := ambiguousEnv(t, refused(), bad)
			e.drain()

			if n, _ := e.nodeRow(); n.State != core.NodeBlocked || n.BlockedReason != core.BlockedTriage {
				t.Fatalf("node = %+v", n)
			}
			if len(e.runtime.Calls()) != 2 || len(e.events(contracts.EventTriageDecided)) != 1 {
				t.Errorf("sessions %d, decisions %d", len(e.runtime.Calls()), len(e.events(contracts.EventTriageDecided)))
			}
		})
	}
}

// One triage session per attempt: the second failure no rule covers goes
// straight to a person.
func TestTriageSessionOnlyOncePerAttempt(t *testing.T) {
	e := ambiguousEnv(t, refused(), verdict("retry", map[string]any{}), step{role: core.RoleImplementer, cause: ports.CauseGuard})
	e.drain()

	calls := e.runtime.Calls()
	if len(calls) != 3 || calls[2].role != core.RoleImplementer {
		t.Fatalf("sessions = %+v", calls)
	}
	if n, _ := e.nodeRow(); n.State != core.NodeBlocked || !strings.Contains(n.BlockedDetail, "no triage rule matched") {
		t.Errorf("node = %+v", n)
	}
}

// The harness crashes during the triage session: the node goes to a person,
// and the session is not run again.
func TestTriageSessionCrash(t *testing.T) {
	e := ambiguousEnv(t, refused(), step{role: contracts.TriageRole, cause: ports.CauseGuard})
	e.drain()

	if n, _ := e.nodeRow(); n.State != core.NodeBlocked || !strings.Contains(n.BlockedDetail, "the triage session did not deliver") {
		t.Fatalf("node = %+v", n)
	}
	if len(e.runtime.Calls()) != 2 {
		t.Errorf("sessions = %d", len(e.runtime.Calls()))
	}
}
