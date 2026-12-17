package core

import (
	"encoding/json"
	"fmt"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// PendingTriage is the failure the session of the triage role is deciding:
// the step that failed, why, the signature the next move carries and, for a
// red gate, the gates that failed.
type PendingTriage struct {
	Step    int
	Detail  string
	Failure *contracts.FailureSignature
	Gates   []ports.GateResult `json:",omitempty"`
}

// TriageNote is what the triage told the implementer about the failure.
type TriageNote struct {
	Summary string
	Reason  string
}

// TriageDone is the session of the triage role that ended.
type TriageDone struct {
	Step   int
	State  string // ports.State*
	Cause  ports.Cause
	Detail string
	Raw    json.RawMessage // the accepted triage-result
}

func (TriageDone) isInput() {}

// TriageResult is the part of the triage-result the core acts on.
type TriageResult struct {
	Action  string `json:"action"`
	Summary string `json:"summary"`
	Reason  string `json:"reason"`
	Params  struct {
		Question string `json:"question"`
	} `json:"params"`
}

// CheckTriageResult reports why a triage-result is not one this version runs:
// switch_harness and split are not accepted, escalate needs a question.
func CheckTriageResult(raw json.RawMessage) ([]string, error) {
	var res TriageResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("triage-result: %w", err)
	}
	switch contracts.TriageAction(res.Action) {
	case contracts.TriageRetry, contracts.TriageSwitchModel:
		return nil, nil
	case contracts.TriageEscalate:
		if res.Params.Question == "" {
			return []string{"$.params.question: escalate needs a question for a person"}, nil
		}
		return nil, nil
	default:
		return []string{fmt.Sprintf("$.action: %q is not accepted; use retry, switch_model or escalate", res.Action)}, nil
	}
}

// askTriage hands a failure no rule matched to the triage role, when the
// project has it and the attempt has not used it: the node waits in place for
// the session. It reports whether it did.
func (d *decider) askTriage(rule TriageRule, p PendingTriage) bool {
	r := d.run()
	if rule.Name != "" || !d.flow.AskTriage || r.TriageSessions > 0 {
		return false
	}
	p.Step, p.Failure = r.Step, d.failure
	r.TriageSessions++
	r.Pending = &p
	d.failure, d.d.Triage = nil, nil
	d.effect(Effect{Kind: EffectTriage, Key: "triage", Step: r.Step, Role: contracts.TriageRole})
	return true
}

// triageDone applies the verdict of the triage role: retry and switch_model
// run the step again (the implementer with the note), escalate and anything
// else this version does not run block the node.
func (d *decider) triageDone(in TriageDone) error {
	r := d.run()
	p := r.Pending
	if p == nil || in.Step != r.Step {
		return fmt.Errorf("%w: triage of step %d, node at step %d", ErrStaleInput, in.Step, r.Step)
	}
	r.Pending, d.failure = nil, p.Failure
	var res TriageResult
	problem := "the triage session did not deliver"
	if in.State == ports.StateFinished && len(in.Raw) > 0 {
		problem = ""
		if err := json.Unmarshal(in.Raw, &res); err != nil {
			return fmt.Errorf("accepted triage-result: %w", err)
		}
		if ps, err := CheckTriageResult(in.Raw); err != nil || len(ps) > 0 {
			problem = fmt.Sprintf("the triage chose an action this version does not run (%q)", res.Action)
		}
	} else if in.Cause != "" {
		problem += " (" + string(in.Cause) + ")"
	}
	action := contracts.TriageAction(res.Action)
	if problem != "" {
		action = contracts.TriageBlock
	}
	d.d.Triage = &contracts.TriageDecided{Rule: contracts.TriageRole, Action: action, Cause: p.Failure.Cause, Stage: p.Failure.Stage, Gate: p.Failure.Gate, Count: r.TriageSessions}
	st := d.flow.Steps[r.Step]
	role := st.Role
	if p.Gates != nil {
		role = RoleImplementer
	}
	switch {
	case problem != "":
		return d.block(BlockedTriage, p.Detail+"; "+problem)
	case action == contracts.TriageEscalate:
		return d.block(BlockedTriage, fmt.Sprintf("%s; triage: %s", p.Detail, res.Params.Question))
	case action == contracts.TriageSwitchModel && d.flow.Fallbacks[role] == "":
		return d.block(BlockedTriage, NoFallbackDetail)
	}
	r.Note = &TriageNote{Summary: res.Summary, Reason: res.Reason}
	if p.Gates != nil {
		if err := d.backToImplementer(st, p.Gates, p.Detail); err != nil {
			return err
		}
	} else if err := d.rerun(st); err != nil {
		return err
	}
	if action == contracts.TriageSwitchModel && d.node().State != NodeBlocked {
		return d.switchModel(SwitchModel{Role: role, Model: d.flow.Fallbacks[role]})
	}
	return nil
}
