package contracts

// TriageAction is what a triage rule does with a failure
// (docs/contracts/config.md#triage).
type TriageAction string

// Actions of the triage table.
const (
	TriageRetry             TriageAction = "retry"                 // a new session of the same step
	TriageReturnImplementer TriageAction = "return_to_implementer" // the implementer fixes it, with the output of the gate
	TriageSwitchModel       TriageAction = "switch_model"          // a new session on the fallback model of the role
	TriageBlock             TriageAction = "block"                 // a person decides
)

// TriageEscalate is what the triage role decides when a person must answer;
// it is not an action of a rule of the table.
const TriageEscalate TriageAction = "escalate"

// TriageRole is the name of the role, and of the rule in triage.decided, that
// decides a failure no rule of the table covers.
const TriageRole = "triage"

// TriageActions lists the actions a rule may take.
func TriageActions() []string {
	return []string{string(TriageRetry), string(TriageReturnImplementer), string(TriageSwitchModel), string(TriageBlock)}
}

// CauseGateFailed is the cause of a failure of the gates of a node.
const CauseGateFailed = "gate_failed"

// TriageDecided is the payload of triage.decided: the rule that decided a
// failure and what the failure was. Rule is empty when no rule matched.
type TriageDecided struct {
	Rule   string       `json:"rule"`
	Action TriageAction `json:"action"`
	Cause  string       `json:"cause"`
	Stage  string       `json:"stage"`
	Gate   string       `json:"gate,omitempty"`
	// Count is how many times the rule decided in the node, this one included.
	Count int `json:"count"`
}
