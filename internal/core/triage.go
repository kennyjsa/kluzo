package core

import (
	"fmt"
	"slices"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// TriageMatch says which failures a rule decides. An empty field matches any
// failure; every field set must match (docs/contracts/config.md#triage).
type TriageMatch struct {
	Cause     string // the cause of the failure signature: a session cause, "timeout" or "gate_failed"
	Stage     string // a role, or "gate"
	Gate      string // the first failed gate
	Signature string // the hash of the failure signature
	// Repeat is how many failures in a row, this one included, have the same
	// signature in the node; 0 does not look at it.
	Repeat int
}

// TriageRule is a row of the triage table: the first rule that matches a
// failure decides it. Max is how many times the rule may decide in a node
// (0 for no limit); a rule that used them all is skipped.
type TriageRule struct {
	Name   string
	Match  TriageMatch
	Action contracts.TriageAction
	Max    int
}

// DefaultTriage is the table a project that does not set triage.rules gets,
// before the final block rule (blockRule)
// (docs/contracts/state-machine.md#triagem).
var DefaultTriage = []TriageRule{
	{Name: "same-failure", Match: TriageMatch{Repeat: 2}, Action: contracts.TriageBlock},
	{Name: "gate-red", Match: TriageMatch{Cause: contracts.CauseGateFailed}, Action: contracts.TriageReturnImplementer},
	{Name: "runtime-retry", Match: TriageMatch{Cause: string(ports.CauseRuntime)}, Action: contracts.TriageRetry, Max: 1},
	{Name: "rate-limit-retry", Match: TriageMatch{Cause: string(ports.CauseRateLimit)}, Action: contracts.TriageRetry, Max: 1},
	{Name: "max-turns-retry", Match: TriageMatch{Cause: string(ports.CauseMaxTurns)}, Action: contracts.TriageRetry, Max: 1},
	{Name: "max-turns-switch", Match: TriageMatch{Cause: string(ports.CauseMaxTurns)}, Action: contracts.TriageSwitchModel, Max: 1},
	{Name: "no-result-retry", Match: TriageMatch{Cause: string(ports.CauseNoResult)}, Action: contracts.TriageRetry, Max: 1},
	{Name: "no-result-switch", Match: TriageMatch{Cause: string(ports.CauseNoResult)}, Action: contracts.TriageSwitchModel, Max: 1},
}

// blockRule ends DefaultTriage when the project has no triage role; with the
// role, a failure no other rule covers goes to its session instead.
var blockRule = TriageRule{Name: "block", Action: contracts.TriageBlock}

// triage decides a failure with the table of the flow. It counts the failure
// in the run (the signature chain and the use of the rule) and records the
// decision. A rule that switches the model is skipped when the role has no
// fallback; no rule at all blocks.
func (d *decider) triage(sig *contracts.FailureSignature, role string) TriageRule {
	r := d.run()
	if r.LastFailure != nil && *r.LastFailure == *sig {
		r.Repeats++
	} else {
		r.Repeats = 1
	}
	r.LastFailure = sig
	rules := d.flow.Triage
	if len(rules) == 0 {
		rules = DefaultTriage
		if !d.flow.AskTriage {
			rules = append(slices.Clone(rules), blockRule)
		}
	}
	rule := TriageRule{Action: contracts.TriageBlock}
	if i := slices.IndexFunc(rules, func(c TriageRule) bool {
		return c.Match.matches(sig, r.Repeats) && (c.Max == 0 || r.Triaged[c.Name] < c.Max) &&
			(c.Action != contracts.TriageSwitchModel || d.flow.Fallbacks[role] != "")
	}); i >= 0 {
		rule = rules[i]
		if r.Triaged == nil {
			r.Triaged = map[string]int{}
		}
		r.Triaged[rule.Name]++
	}
	d.d.Triage = &contracts.TriageDecided{Rule: rule.Name, Action: rule.Action, Cause: sig.Cause, Stage: sig.Stage, Gate: sig.Gate, Count: r.Triaged[rule.Name]}
	return rule
}

func (m TriageMatch) matches(sig *contracts.FailureSignature, repeats int) bool {
	return (m.Cause == "" || m.Cause == sig.Cause) && (m.Stage == "" || m.Stage == sig.Stage) &&
		(m.Gate == "" || m.Gate == sig.Gate) && (m.Signature == "" || m.Signature == sig.Hash) && repeats >= m.Repeat
}

// ruleDetail adds the rule that decided to the reason a node blocks.
func ruleDetail(detail string, rule TriageRule) string {
	if rule.Name == "" {
		return detail + "; no triage rule matched"
	}
	return fmt.Sprintf("%s; triage rule %s", detail, rule.Name)
}
