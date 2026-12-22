package supervisor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// suggesting turns on routing.mode: suggest in the project.
func suggesting(t *testing.T, repo string) {
	t.Helper()
	path := filepath.Join(repo, ".kluzo", "kluzo.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, "\nrouting:\n  mode: suggest\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func routeEnv(t *testing.T, steps ...step) *env {
	return newEnvWith(t, envOpts{prepare: func(repo string) { suggesting(t, repo) }}, steps...)
}

func routed(model string) step {
	return step{role: contracts.RouterRole, results: []any{map[string]any{
		"v": 1, "summary": "small change", "confidence": 0.9, "reason": "one endpoint",
		"implementer": map[string]any{"harness": "claude-code", "model": model},
		"reviewer":    map[string]any{"harness": "claude-code", "model": "sonnet"},
	}}}
}

func nodeRouted(t *testing.T, e *env) contracts.NodeRouted {
	t.Helper()
	evs := e.events(contracts.EventNodeRouted)
	if len(evs) != 1 {
		t.Fatalf("node.routed = %d events, want 1", len(evs))
	}
	var p contracts.NodeRouted
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// With routing.mode: suggest the router runs once, read-only, before the
// implementer; the suggestion goes to the journal and the node runs with the
// model of the plan (AC1, AC2).
func TestRouterSuggestsAndTheNodeRunsWithThePlansModel(t *testing.T) {
	e := routeEnv(t, routed("haiku"), impl(implemented()), rev(reviewed(true, nil)))
	e.drain()

	calls := e.runtime.Calls()
	if len(calls) != 3 || calls[0].role != contracts.RouterRole || calls[0].model != "haiku" || calls[1].role != core.RoleImplementer || calls[1].model != "sonnet" {
		t.Fatalf("sessions = %+v", calls)
	}
	for _, want := range []string{"Create the agenda endpoints.", "Areas: agenda", "Estimated size: small", "AC1"} {
		if !strings.Contains(calls[0].prompt, want) {
			t.Errorf("the router prompt lacks %q:\n%s", want, calls[0].prompt)
		}
	}
	p := nodeRouted(t, e)
	if p.Suggestion == nil || p.Suggestion.Implementer.Model != "haiku" || p.Suggestion.Reviewer.Model != "sonnet" || p.Suggestion.Confidence != 0.9 || p.Suggestion.Reason != "one endpoint" || p.Error != "" {
		t.Errorf("suggestion = %+v", p)
	}
	if p.Planned.Implementer.Model != "sonnet" || p.Planned.Implementer.Harness == "" {
		t.Errorf("planned = %+v", p.Planned)
	}
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
		t.Errorf("node = %s", n.State)
	}
}

// The default is off: no router session, no event.
func TestRouterDoesNotRunByDefault(t *testing.T) {
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	e.drain()

	if calls := e.runtime.Calls(); len(calls) != 2 || calls[0].role != core.RoleImplementer {
		t.Fatalf("sessions = %+v", calls)
	}
	if got := e.events(contracts.EventNodeRouted); len(got) != 0 {
		t.Errorf("node.routed = %v", got)
	}
}

// A router that fails, or delivers a result the core does not accept, does not
// block the node: the event says why and the node goes on (AC4).
func TestRouterFailureDoesNotBlockTheNode(t *testing.T) {
	bad := routed("haiku")
	bad.results = []any{map[string]any{"v": 1, "summary": "x", "confidence": 2, "reason": "r",
		"implementer": map[string]any{"harness": "claude-code", "model": "haiku"},
		"reviewer":    map[string]any{"harness": "claude-code", "model": "haiku"}}, "still not a route"}
	for name, st := range map[string]step{
		"session fails":  {role: contracts.RouterRole, cause: ports.CauseMaxTurns},
		"invalid result": bad,
	} {
		t.Run(name, func(t *testing.T) {
			e := routeEnv(t, st, impl(implemented()), rev(reviewed(true, nil)))
			e.drain()

			if p := nodeRouted(t, e); p.Suggestion != nil || p.Error == "" {
				t.Errorf("node.routed = %+v, want an error and no suggestion", p)
			}
			if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
				t.Errorf("node = %s (%s)", n.State, n.BlockedDetail)
			}
			if calls := e.runtime.Calls(); calls[len(calls)-2].role != core.RoleImplementer {
				t.Errorf("sessions = %+v", calls)
			}
		})
	}
}

// The router runs once per node: a second attempt does not route again.
func TestRouterRunsOncePerNode(t *testing.T) {
	e := routeEnv(t, routed("haiku"), impl(implemented()), rev(reviewed(false, nil)), impl(implemented()), rev(reviewed(true, nil)))
	e.drain()

	n := 0
	for _, c := range e.runtime.Calls() {
		if c.role == contracts.RouterRole {
			n++
		}
	}
	if n != 1 || len(e.events(contracts.EventNodeRouted)) != 1 {
		t.Errorf("router sessions = %d, node.routed = %d", n, len(e.events(contracts.EventNodeRouted)))
	}
}
