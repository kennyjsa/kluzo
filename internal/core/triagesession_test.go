package core

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// askingFlow has a table that covers only runtime failures, and the triage
// role: a refusal or a red gate matches no rule.
func askingFlow() Flow {
	f := testFlow
	f.AskTriage = true
	f.Fallbacks = map[string]string{RoleImplementer: "opus"}
	f.Triage = []TriageRule{{Name: "runtime", Match: TriageMatch{Cause: string(ports.CauseRuntime)}, Action: contracts.TriageRetry, Max: 1}}
	return f
}

func triageEffect(d Decision) (Effect, bool) {
	for _, e := range d.Effects {
		if e.Kind == EffectTriage {
			return e, true
		}
	}
	return Effect{}, false
}

func verdict(step int, action string, params string) TriageDone {
	raw := `{"v":1,"summary":"look at a.go:3","reason":"out_of_turns","action":"` + action + `","params":` + params + `}`
	return TriageDone{Step: step, State: ports.StateFinished, Raw: json.RawMessage(raw)}
}

// No rule matches: the node waits in place for the triage session, which is
// asked once, and the table is not recorded as having decided.
func TestTriageSessionAskedWhenNoRuleMatches(t *testing.T) {
	s, ds := playWith(t, askingFlow(), Dispatch{}, failedSession(ports.CauseRefusal, "no"))
	e, ok := triageEffect(ds[1])
	if !ok || e.Step != 0 || e.Role != contracts.TriageRole {
		t.Fatalf("effects = %v", kindsOf(ds[1]))
	}
	if s.Node.State != NodeRunning || s.Run.Pending == nil || s.Run.TriageSessions != 1 || ds[1].Triage != nil {
		t.Errorf("node %s, run %+v, triage %+v", s.Node.State, s.Run, ds[1].Triage)
	}
	_, plain := playWith(t, testFlow, Dispatch{}, failedSession(ports.CauseRefusal, "no"))
	if _, ok := triageEffect(plain[1]); ok {
		t.Error("a project without the triage role asked for a session")
	}
}

// Each accepted action, and what it does to the node.
func TestTriageSessionActions(t *testing.T) {
	fail := failedSession(ports.CauseRefusal, "no")
	t.Run("retry runs the step again with the note", func(t *testing.T) {
		s, ds := playWith(t, askingFlow(), Dispatch{}, fail, verdict(0, "retry", `{}`))
		d := ds[2]
		if s.Node.State != NodeRunning || lastSession(t, d).Resume || s.Run.Note == nil || s.Run.Note.Summary != "look at a.go:3" || s.Run.Pending != nil {
			t.Fatalf("node %s, run %+v", s.Node.State, s.Run)
		}
		if tr := d.Triage; tr == nil || tr.Rule != contracts.TriageRole || tr.Action != contracts.TriageRetry || tr.Cause != "refusal" || tr.Stage != RoleImplementer {
			t.Errorf("triage.decided = %+v", tr)
		}
		if got := s.Run.ModelFor(RoleImplementer, "sonnet"); got != "sonnet" {
			t.Errorf("model = %s", got)
		}
	})
	t.Run("switch_model moves the role to its fallback", func(t *testing.T) {
		s, ds := playWith(t, askingFlow(), Dispatch{}, fail, verdict(0, "switch_model", `{}`))
		if s.Node.State != NodeRunning || s.Run.ModelFor(RoleImplementer, "sonnet") != "opus" || ds[2].Triage.Action != contracts.TriageSwitchModel {
			t.Fatalf("node %s, run %+v", s.Node.State, s.Run)
		}
		_ = lastSession(t, ds[2])
	})
	t.Run("switch_model without a fallback blocks", func(t *testing.T) {
		f := askingFlow()
		f.Fallbacks = nil
		s, ds := playWith(t, f, Dispatch{}, fail, verdict(0, "switch_model", `{}`))
		if s.Node.State != NodeBlocked || ds[2].Moves[0].Detail != NoFallbackDetail {
			t.Fatalf("node %s, moves %+v", s.Node.State, ds[2].Moves)
		}
	})
	t.Run("escalate blocks with the question in the detail and the notification", func(t *testing.T) {
		s, ds := playWith(t, askingFlow(), Dispatch{}, fail, verdict(0, "escalate", `{"question":"may a.go change b.go?"}`))
		var body string
		for _, e := range ds[2].Effects {
			if e.Kind == EffectNotify {
				body = e.Body
			}
		}
		if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage || !strings.Contains(ds[2].Moves[0].Detail, "may a.go change b.go?") || !strings.Contains(body, "may a.go change b.go?") {
			t.Fatalf("node %+v, detail %q, notification %q", s.Node, ds[2].Moves[0].Detail, body)
		}
		if ds[2].Triage.Action != contracts.TriageEscalate {
			t.Errorf("triage.decided = %+v", ds[2].Triage)
		}
	})
}

// An answer this version does not run, or no answer, hands the node to a person.
func TestTriageSessionInvalidOutput(t *testing.T) {
	tests := []struct {
		name string
		done TriageDone
		want string
	}{
		{"switch_harness", verdict(0, "switch_harness", `{"harness":"opencode"}`), "does not run"},
		{"split", verdict(0, "split", `{"subtasks_as_nodes":[]}`), "does not run"},
		{"escalate without a question", verdict(0, "escalate", `{}`), "does not run"},
		{"no result", TriageDone{Step: 0, State: ports.StateFinished}, "did not deliver"},
		{"crashed session", TriageDone{Step: 0, State: ports.StateFailed, Cause: ports.CauseRuntime}, "did not deliver (runtime)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, ds := playWith(t, askingFlow(), Dispatch{}, failedSession(ports.CauseRefusal, "no"), tt.done)
			if s.Node.State != NodeBlocked || !strings.Contains(ds[2].Moves[0].Detail, tt.want) || s.Run.Note != nil || s.Run.Pending != nil {
				t.Fatalf("node %s, detail %q", s.Node.State, ds[2].Moves[0].Detail)
			}
			if ds[2].Triage.Action != contracts.TriageBlock {
				t.Errorf("triage.decided = %+v", ds[2].Triage)
			}
		})
	}
}

// One session per attempt: the second ambiguous failure goes to a person; a new
// attempt may ask again. A verdict of a step the node left is stale.
func TestTriageSessionOncePerAttempt(t *testing.T) {
	s, ds := playWith(t, askingFlow(), Dispatch{}, failedSession(ports.CauseRefusal, "a"), verdict(0, "retry", `{}`), failedSession(ports.CauseGuard, "b"))
	if _, ok := triageEffect(ds[3]); ok || s.Node.State != NodeBlocked || !strings.Contains(ds[3].Moves[0].Detail, "no triage rule matched") {
		t.Fatalf("node %s, effects %v", s.Node.State, kindsOf(ds[3]))
	}
	s, _ = playWith(t, askingFlow(), Dispatch{}, failedSession(ports.CauseRefusal, "a"), verdict(0, "retry", `{}`), implDone(0))
	if s.Run.Note != nil {
		t.Error("the note outlived the implementer session that read it")
	}
	if _, err := Apply(NodeFlow{Node: Node{State: NodeRunning}}, verdict(0, "retry", `{}`), askingFlow(), flowLimits); err == nil {
		t.Error("a verdict with no failure pending was applied")
	}
}

// A red gate no rule covers is also decided by the session: retry sends the
// implementer back with the gate output, once.
func TestTriageSessionForGates(t *testing.T) {
	s, ds := playWith(t, askingFlow(), Dispatch{}, implDone(0), gatesWith(1, "boom"))
	if _, ok := triageEffect(ds[2]); !ok || s.Run.Pending == nil || len(s.Run.Pending.Gates) != 1 {
		t.Fatalf("effects = %v", kindsOf(ds[2]))
	}
	s, ds = playWith(t, askingFlow(), Dispatch{}, implDone(0), gatesWith(1, "boom"), verdict(1, "retry", `{}`))
	if s.Node.State != NodeRunning || s.Run.Step != 0 || len(s.Run.GateFailures) != 1 || s.Run.Note == nil {
		t.Fatalf("node %s, run %+v", s.Node.State, s.Run)
	}
	_ = lastSession(t, ds[3])
}
