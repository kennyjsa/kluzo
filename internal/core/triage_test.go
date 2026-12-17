package core

import (
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

func failedSession(cause ports.Cause, detail string) SessionDone {
	return SessionDone{Step: 0, State: ports.StateFailed, Cause: cause, Detail: detail}
}

// playWith is play on a flow with the fallbacks and the triage table given.
func playWith(t *testing.T, f Flow, inputs ...Input) (NodeFlow, []Decision) {
	t.Helper()
	s := NodeFlow{Node: Node{State: NodeReady}}
	var ds []Decision
	for i, in := range inputs {
		d, err := Apply(s, in, f, flowLimits)
		if err != nil {
			t.Fatalf("input %d (%T): %v", i, in, err)
		}
		explained(t, d)
		s, ds = d.Next, append(ds, d)
	}
	return s, ds
}

// The built-in table, one failure at a time: what each cause does the first
// time, then after the rule ran out, with and without a fallback model.
func TestTriageDefaultTable(t *testing.T) {
	withFallback := testFlow
	withFallback.Fallbacks = map[string]string{RoleImplementer: "opus"}
	tests := []struct {
		name     string
		flow     Flow
		failures []SessionDone
		state    NodeState
		rule     string
		action   contracts.TriageAction
		switched string
	}{
		{"runtime retries once", testFlow, []SessionDone{failedSession(ports.CauseRuntime, "a")}, NodeRunning, "runtime-retry", contracts.TriageRetry, ""},
		{"runtime then block", testFlow, []SessionDone{failedSession(ports.CauseRuntime, "a"), failedSession(ports.CauseRuntime, "b")}, NodeBlocked, "block", contracts.TriageBlock, ""},
		{"rate limit retries once", testFlow, []SessionDone{failedSession(ports.CauseRateLimit, "a")}, NodeRunning, "rate-limit-retry", contracts.TriageRetry, ""},
		{"max turns retries once", withFallback, []SessionDone{failedSession(ports.CauseMaxTurns, "a")}, NodeRunning, "max-turns-retry", contracts.TriageRetry, ""},
		{"max turns then switches", withFallback, []SessionDone{failedSession(ports.CauseMaxTurns, "a"), failedSession(ports.CauseMaxTurns, "b")}, NodeRunning, "max-turns-switch", contracts.TriageSwitchModel, "opus"},
		{"max turns then block", withFallback, []SessionDone{failedSession(ports.CauseMaxTurns, "a"), failedSession(ports.CauseMaxTurns, "b"), failedSession(ports.CauseMaxTurns, "c")}, NodeBlocked, "block", contracts.TriageBlock, "opus"},
		{"max turns without fallback skips the switch", testFlow, []SessionDone{failedSession(ports.CauseMaxTurns, "a"), failedSession(ports.CauseMaxTurns, "b")}, NodeBlocked, "block", contracts.TriageBlock, ""},
		{"no result retries once", withFallback, []SessionDone{{Step: 0, State: ports.StateFinished}}, NodeRunning, "no-result-retry", contracts.TriageRetry, ""},
		{"no result then switches", withFallback, []SessionDone{failedSession(ports.CauseNoResult, "a"), failedSession(ports.CauseNoResult, "b")}, NodeRunning, "no-result-switch", contracts.TriageSwitchModel, "opus"},
		{"the same failure twice blocks", withFallback, []SessionDone{failedSession(ports.CauseMaxTurns, "same"), failedSession(ports.CauseMaxTurns, "same")}, NodeBlocked, "same-failure", contracts.TriageBlock, ""},
		{"refusal is a person's", testFlow, []SessionDone{failedSession(ports.CauseRefusal, "no")}, NodeBlocked, "block", contracts.TriageBlock, ""},
		{"guard is a person's", testFlow, []SessionDone{failedSession(ports.CauseGuard, "no")}, NodeBlocked, "block", contracts.TriageBlock, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := []Input{Dispatch{}}
			for _, f := range tt.failures {
				in = append(in, f)
			}
			s, ds := playWith(t, tt.flow, in...)
			last := ds[len(ds)-1]
			if s.Node.State != tt.state || last.Triage == nil || last.Triage.Rule != tt.rule || last.Triage.Action != tt.action {
				t.Fatalf("node %s, decision %+v", s.Node.State, last.Triage)
			}
			if got := s.Run.ModelFor(RoleImplementer, "sonnet"); (tt.switched == "") != (got == "sonnet") {
				t.Errorf("model = %s, want switched to %q", got, tt.switched)
			}
			if tt.state == NodeRunning && (lastSession(t, last).Resume || s.Run.Implementer != nil) {
				t.Error("the new session must not resume the failed one")
			}
			if tt.state == NodeBlocked && !strings.Contains(last.Moves[0].Detail, "triage rule "+tt.rule) {
				t.Errorf("detail %q does not name the rule", last.Moves[0].Detail)
			}
		})
	}
}

// The gate rule returns the failure to the implementer as before; the same red
// output twice in a row blocks; a rule of the project replaces the table.
func TestTriageGates(t *testing.T) {
	_, ds := play(t, Dispatch{}, implDone(0), gatesWith(1, "one"))
	if tr := ds[2].Triage; tr == nil || tr.Rule != "gate-red" || tr.Action != contracts.TriageReturnImplementer || tr.Cause != contracts.CauseGateFailed || tr.Stage != "gate" || tr.Gate != "a" {
		t.Errorf("a red gate: %+v", tr)
	}
	s, ds := play(t, Dispatch{}, implDone(0), gatesWith(1, "same"), implDone(0), gatesWith(1, "same"))
	if s.Node.State != NodeBlocked || ds[4].Triage.Rule != "same-failure" {
		t.Errorf("the same red gate twice: %+v, %+v", s.Node, ds[4].Triage)
	}

	f := testFlow
	f.Triage = []TriageRule{{Name: "stop-build", Match: TriageMatch{Stage: "gate", Gate: "a"}, Action: contracts.TriageBlock}}
	s, ds = playWith(t, f, Dispatch{}, implDone(0), gatesWith(1, "one"))
	if s.Node.State != NodeBlocked || ds[2].Triage.Rule != "stop-build" {
		t.Errorf("the rule of the project: %+v, %+v", s.Node, ds[2].Triage)
	}
}

// The first rule that matches decides, a rule is skipped after its max, and a
// failure no rule matches blocks.
func TestTriageOrderMaxAndNoMatch(t *testing.T) {
	f := testFlow
	f.Triage = []TriageRule{
		{Name: "by-hash", Match: TriageMatch{Signature: NewSignature("runtime", "implementer", "", "known").Hash}, Action: contracts.TriageBlock},
		{Name: "twice", Match: TriageMatch{Cause: "runtime", Stage: "implementer"}, Action: contracts.TriageRetry, Max: 2},
	}
	s, ds := playWith(t, f, Dispatch{}, failedSession(ports.CauseRuntime, "a"), failedSession(ports.CauseRuntime, "b"))
	if s.Node.State != NodeRunning || ds[2].Triage.Rule != "twice" || ds[2].Triage.Count != 2 || s.Run.Triaged["twice"] != 2 {
		t.Fatalf("second use: %+v, %+v", s.Node, ds[2].Triage)
	}
	s, ds = playWith(t, f, Dispatch{}, failedSession(ports.CauseRuntime, "a"), failedSession(ports.CauseRuntime, "b"), failedSession(ports.CauseRuntime, "c"))
	if tr := ds[3].Triage; s.Node.State != NodeBlocked || tr.Rule != "" || tr.Action != contracts.TriageBlock || !strings.Contains(ds[3].Moves[0].Detail, "no triage rule matched") {
		t.Fatalf("no rule left: %+v, %+v", s.Node, tr)
	}
	s, ds = playWith(t, f, Dispatch{}, failedSession(ports.CauseRuntime, "known"))
	if s.Node.State != NodeBlocked || ds[1].Triage.Rule != "by-hash" {
		t.Errorf("by signature: %+v, %+v", s.Node, ds[1].Triage)
	}
}

// What the table does not decide: auth, credentials, host and budget keep
// their own path, and no decision is recorded.
func TestTriageLeavesAuthAndBudgetOut(t *testing.T) {
	for _, c := range []ports.Cause{ports.CauseAuth, ports.CauseHostCredentials, ports.CauseHostCheck, ports.CauseBudget} {
		_, ds := play(t, Dispatch{}, failedSession(c, "x"))
		if ds[1].Triage != nil {
			t.Errorf("%s was triaged: %+v", c, ds[1].Triage)
		}
	}
}
