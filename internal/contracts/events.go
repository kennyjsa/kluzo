package contracts

import (
	"encoding/json"
	"fmt"
)

// Journal event kinds the store projects (docs/contracts/events.md). The other
// kinds (session, tool, gate…) go to the journal untouched until a projection
// needs them.
const (
	EventWorkspaceCreated    = "workspace.created"
	EventWorkspaceTransition = "workspace.transition"
	EventNodeAdded           = "node.added"
	EventNodeTransition      = "node.transition"
	EventEdgeAdded           = "edge.added"
	EventMergeDone           = "merge.done"
	EventAreaDeviation       = "area.deviation"
	EventGateStarted         = "gate.started"
	EventGateFinished        = "gate.finished"
	// EventPROpened records the PR milestone → main the closing opened, so
	// the merge on main can be observed (provisional, docs/planning/questions.md).
	EventPROpened = "pr.opened"
	// EventNodeFlow records the progress of a node through its flow (step,
	// findings, the session to resume), so a restart continues from the last
	// role that finished.
	EventNodeFlow = "node.flow"
	// EventNodeRouted records the suggestion of the router for a node, or the
	// failure of the router; the node runs with the model of the plan.
	EventNodeRouted = "node.routed"
)

// Journal-only kinds the supervisor writes.
const (
	EventMergeRebased   = "merge.rebased"
	EventMergeFreshness = "merge.freshness"
	EventEffectFailed   = "effect.failed"
	EventEffectRetried  = "effect.retried"
	EventBudgetAlert    = "budget.alert"
	// EventBudgetExhausted records the pause of the workspace when the cost
	// of the milestone reached its budget; EventBudgetRaised, the person who
	// raised the budget to resume it.
	EventBudgetExhausted = "budget.exhausted"
	EventBudgetRaised    = "budget.raised"
	EventSessionStalled  = "session.stalled"
	// EventQueueWarned records that a node waited for an area longer than
	// scheduler.queue_warn.
	EventQueueWarned = "queue.warned"
	// EventModelSwitched records switch_model: the role of a node moved to
	// its fallback model for the rest of the attempt.
	EventModelSwitched = "model.switched"
	// EventTriageDecided records the rule of the triage table that decided a
	// failure of a node, and what it decided.
	EventTriageDecided   = "triage.decided"
	EventProposalCreated = "proposal.created"
	EventProposalDecided = "proposal.decided"
	// EventQuestionAsked records a kluzo_ask escalation: the question, kept
	// for the answer that comes with a comment on the issue.
	EventQuestionAsked = "question.asked"
	// EventQuestionAnswered records the answer of a person to a question,
	// from the CLI or from a comment on the issue.
	EventQuestionAnswered = "question.answered"
	// EventDecisionRecorded records a kluzo_decision: a choice an agent took
	// under ambiguity, without stopping.
	EventDecisionRecorded = "decision.recorded"
	EventPlanApproved     = "plan.approved"
	// EventContextFrozen records an item of context: kluzo plan copied it,
	// frozen, into the workspace, with the hash of what was copied.
	EventContextFrozen = "context.frozen"
	// EventTestReplaced records the tests an attempt renamed or rewrote in a
	// test file it kept, and those that moved to another (ADR 0027).
	EventTestReplaced = "guard.test_replaced"
	// EventMilestoneSynced records main merged into the milestone branch
	// between two integrations, and EventMilestoneSyncFailed the sync that
	// paused the workspace (ADR 0003).
	EventMilestoneSynced     = "milestone.synced"
	EventMilestoneSyncFailed = "milestone.sync_failed"
	// EventMilestoneTagged records the annotated tag of the plan on the merge
	// commit of the milestone, and EventBranchesDeleted the branches the
	// closing deleted from the remote.
	EventMilestoneTagged = "milestone.tagged"
	EventBranchesDeleted = "milestone.branches_deleted"
)

// MilestoneTagged is the payload of milestone.tagged: the tag is on the remote,
// at the commit sha (the merge commit of the milestone on main).
type MilestoneTagged struct {
	Tag string `json:"tag"`
	SHA string `json:"sha"`
}

// BranchesDeleted is the payload of milestone.branches_deleted: the branches
// of the workspace this closing deleted from the remote; one already absent is
// not listed.
type BranchesDeleted struct {
	Branches []string `json:"branches"`
}

// Causes of milestone.sync_failed.
const (
	SyncConflict = "conflict"
	SyncGates    = "gates"
)

// MilestoneSynced is the payload of milestone.synced: the milestone branch
// went from before_sha to after_sha, the merge commit of main_sha.
type MilestoneSynced struct {
	BeforeSHA string `json:"before_sha"`
	AfterSHA  string `json:"after_sha"`
	MainSHA   string `json:"main_sha"`
}

// Line says the sync for a person: the main commit and the branch before and
// after, each by its first 7 characters.
func (s MilestoneSynced) Line() string {
	sha7 := func(sha string) string { return sha[:min(len(sha), 7)] }
	return "sync main " + sha7(s.MainSHA) + ": milestone " + sha7(s.BeforeSHA) + " -> " + sha7(s.AfterSHA)
}

// MilestoneSyncFailed is the payload of milestone.sync_failed: main_sha could
// not be merged (cause SyncConflict, with the files in conflict) or the gates
// were red after the merge (cause SyncGates, with the gates in detail). The
// milestone branch was not touched.
type MilestoneSyncFailed struct {
	MainSHA string   `json:"main_sha"`
	Cause   string   `json:"cause"`
	Files   []string `json:"files,omitempty"`
	Detail  string   `json:"detail,omitempty"`
}

// PlanApproved is the payload of plan.approved.
type PlanApproved struct {
	PlanVersion   int    `json:"plan_version"`
	CreatedIssues []int  `json:"created_issues"`
	By            string `json:"by"`
}

// Proposal kinds and states used so far.
const (
	ProposalChange  = "change"
	ProposalPending = "pending"
	// ProposalApproved and ProposalRejected are the decisions of a person.
	ProposalApproved = "approved"
	ProposalRejected = "rejected"
)

// ProposalCreated is the payload of proposal.created. Payload depends on
// the kind: for a change, {changes: [{path, reason, sha256}]}.
type ProposalCreated struct {
	ProposalID string          `json:"proposal_id"`
	Kind       string          `json:"kind"`
	State      string          `json:"state,omitempty"`
	Blocking   bool            `json:"blocking,omitempty"`
	Payload    json.RawMessage `json:"payload,omitempty"`
}

// QuestionAsked is the payload of question.asked. Snippet is the quoted code,
// already redacted.
type QuestionAsked struct {
	QuestionID string   `json:"question_id"`
	Blocking   bool     `json:"blocking,omitempty"`
	Question   string   `json:"question"`
	Why        string   `json:"why"`
	Options    []string `json:"options,omitempty"`
	Snippet    *Snippet `json:"snippet,omitempty"`
}

// DecisionRecorded is the payload of decision.recorded. Author is the role of
// the session that decided; the node is the one of the event.
type DecisionRecorded struct {
	DecisionID string `json:"decision_id"`
	Author     string `json:"author"`
	Title      string `json:"title"`
	Rationale  string `json:"rationale"`
}

// QuestionAnswered is the payload of question.answered: who answered and what.
type QuestionAnswered struct {
	QuestionID string `json:"question_id"`
	By         string `json:"by"`
	Answer     string `json:"answer"`
}

// Snippet is a quoted range of a file of the worktree: lines Start to End,
// counted from 1.
type Snippet struct {
	File  string `json:"file"`
	Start int    `json:"start"`
	End   int    `json:"end"`
	Text  string `json:"text,omitempty"`
}

// ProposalDecided is the payload of proposal.decided.
type ProposalDecided struct {
	ProposalID string `json:"proposal_id"`
	Kind       string `json:"kind"`
	State      string `json:"state"` // ProposalApproved | ProposalRejected
	By         string `json:"by"`
}

// BudgetScopeMilestone is the scope of the budget alert of the milestone.
const BudgetScopeMilestone = "milestone"

// BudgetAlert is the payload of budget.alert.
type BudgetAlert struct {
	Scope          string `json:"scope"`
	SpentUSDMicros int64  `json:"spent_usd_micros"`
	LimitUSDMicros int64  `json:"limit_usd_micros"`
}

// BudgetExhausted is the payload of budget.exhausted: what the milestone
// spent, its budget, and the issues of the nodes that wait for a session.
type BudgetExhausted struct {
	SpentUSDMicros int64    `json:"spent_usd_micros"`
	LimitUSDMicros int64    `json:"limit_usd_micros"`
	Stopped        []string `json:"stopped"`
}

// BudgetRaised is the payload of budget.raised: the budget before and after,
// and who raised it (a login of tracker.operators).
type BudgetRaised struct {
	FromUSDMicros int64  `json:"from_usd_micros"`
	USDMicros     int64  `json:"usd_micros"`
	By            string `json:"by"`
}

// SessionStalled is the payload of session.stalled: the session got no event
// from the harness for IdleMS; LastKind is the kind of the last one.
type SessionStalled struct {
	IdleMS   int64  `json:"idle_ms"`
	LastKind string `json:"last_kind"`
}

// QueueWarned is the payload of queue.warned: the node waited WaitedMS for the
// Areas, held by the nodes of Held (issue references).
type QueueWarned struct {
	WaitedMS int64    `json:"waited_ms"`
	Areas    []string `json:"areas"`
	Held     []string `json:"held"`
}

// ModelSwitched is the payload of model.switched.
type ModelSwitched struct {
	Role string `json:"role"`
	From string `json:"from"`
	To   string `json:"to"`
}

// ContextFrozen is the payload of context.frozen. Kind is repo or folder;
// Source is the repository URL or the folder of the project; Commit is set for
// a repo; Hash is the sha256 of the copied tree.
type ContextFrozen struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
	Commit string `json:"commit,omitempty"`
	Hash   string `json:"hash"`
}

// WorkspaceCreated is the payload of workspace.created: the facts the
// workspace row needs that no transition carries (docs/contracts/events.md).
type WorkspaceCreated struct {
	ID      string `json:"id"`
	Branch  string `json:"branch"`
	BaseSHA string `json:"base_sha"`
	// Base is the milestone the plan starts from (base: in the plan), whose
	// branch head BaseSHA is; empty when it starts from main.
	Base            string `json:"base,omitempty"`
	Profile         string `json:"profile,omitempty"`
	BudgetUSDMicros int64  `json:"budget_usd_micros,omitempty"`
	// NodeTargetUSDMicros is the cost per node the plan aims at
	// (budget.node_target_usd); zero when the plan has none.
	NodeTargetUSDMicros int64 `json:"node_target_usd_micros,omitempty"`
	// MilestoneRef is the milestone in the tracker (its number on GitHub),
	// which the approval reads the plan's graph from again.
	MilestoneRef string `json:"milestone_ref,omitempty"`
	// PlanSource says where the plan came from when kluzo plan read it from a
	// git ref; nil when it came from the checkout.
	PlanSource *PlanSource `json:"plan_source,omitempty"`
}

// PlanSource is the origin of a plan read from a git ref: the ref asked for,
// the commit it resolved to and the sha256 of the plan file, which kluzo
// approve checks against the copy kept in the workspace.
type PlanSource struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Hash string `json:"hash"`
}

// String is the origin in one line, for kluzo status and the PR.
func (s PlanSource) String() string {
	return fmt.Sprintf("%s @ %s (sha256 %s)", s.Ref, s.SHA[:min(len(s.SHA), 12)], s.Hash[:min(len(s.Hash), 12)])
}

// WorkspaceTransition is the payload of workspace.transition.
type WorkspaceTransition struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// NodeBudget is the budget of one node.
type NodeBudget struct {
	Attempts  int   `json:"attempts"`
	Minutes   int   `json:"minutes"`
	USDMicros int64 `json:"usd_micros"`
}

// NodeAdded is the payload of node.added; the node id is the event's node_id.
type NodeAdded struct {
	IssueRef string     `json:"issue_ref"`
	Title    string     `json:"title"`
	Areas    []string   `json:"areas"`
	Budget   NodeBudget `json:"budget"`
}

// NodeFlow is the payload of node.flow: the step index, and the whole run of
// the core (core.Run) as the supervisor stores it.
type NodeFlow struct {
	Step int             `json:"step"`
	Run  json.RawMessage `json:"run"`
}

// GateRun is the payload of gate.started and gate.finished; the finished one
// carries the state and the log.
type GateRun struct {
	Gate   string `json:"gate"`
	SHA    string `json:"sha"`
	State  string `json:"state,omitempty"`
	LogRef string `json:"log_ref,omitempty"`
	// Findings counts the structured failures the run reported (the findings
	// of a checker, the failed tests); only in gate.finished.
	Findings int `json:"findings,omitempty"`
}

// EffectFailed is the payload of effect.failed: an effect of the outbox that
// gave up (docs/contracts/data-model.md).
type EffectFailed struct {
	EffectID  string `json:"effect_id"`
	Kind      string `json:"kind"`
	Attempts  int    `json:"attempts"`
	LastError string `json:"last_error"`
}

// EffectRetried is the payload of effect.retried: a person returned a failed
// effect to pending (kluzo effect retry, docs/contracts/data-model.md).
type EffectRetried struct {
	EffectID string `json:"effect_id"`
	Kind     string `json:"kind"`
	By       string `json:"by"`
}

// NodeTransition is the payload of node.transition.
type NodeTransition struct {
	From          string `json:"from"`
	To            string `json:"to"`
	Reason        string `json:"reason"`
	Attempt       int    `json:"attempt"`
	Round         int    `json:"round"`
	BlockedReason string `json:"blocked_reason,omitempty"`
	// Detail says why for a person: always set on a move to blocked or
	// failed (the finding or criterion, the cause of the session, the
	// gate…), and on a cancel, by whom and what the node had before.
	Detail string `json:"detail,omitempty"`
	// Signature says which failure a return by failure is, so two returns
	// can be told equal; absent in the journals written before it and in
	// the moves that are not a failure.
	Signature *FailureSignature `json:"signature,omitempty"`
}

// FailureSignature identifies a failure: its cause, the stage that failed (a
// role, "gate" or "integration"), the gate when there is one and a short hash
// of the first error line, normalized (core.NewSignature).
type FailureSignature struct {
	Cause string `json:"cause"`
	Stage string `json:"stage"`
	Gate  string `json:"gate,omitempty"`
	Hash  string `json:"hash"`
}

// EdgeAdded is the payload of edge.added.
type EdgeAdded struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

// MergeDone is the payload of merge.done; the node id is the event's node_id.
type MergeDone struct {
	MergeSHA string `json:"merge_sha"`
}

// MergeRebased is the payload of merge.rebased: the node branch rebased on
// the milestone tip base_sha, now at head_sha.
type MergeRebased struct {
	BaseSHA string `json:"base_sha"`
	HeadSHA string `json:"head_sha"`
}

// MergeFreshness is the payload of merge.freshness: the gates run again when
// the milestone tip moved since the commit the review judged (ADR 0009).
type MergeFreshness struct {
	ReviewedSHA string `json:"reviewed_sha"`
	TipSHA      string `json:"tip_sha"`
	Rerun       bool   `json:"rerun"`
}

// AreaDeviation is the payload of area.deviation (ADR 0011): the node touched
// areas it did not declare; they are added to the node.
type AreaDeviation struct {
	Declared []string `json:"declared"`
	Touched  []string `json:"touched"`
	Files    []string `json:"files"`
}

// ReplacedFile is a test file in which as many declarations of one form were
// added as removed, or more (ADR 0027, case 2); the lines are cut and redacted.
type ReplacedFile struct {
	Path    string   `json:"path"`
	Form    string   `json:"form"`
	Removed []string `json:"removed"`
	Added   []string `json:"added"`
}

// MovedTest is a named test declaration that moved to another test file.
type MovedTest struct {
	From string `json:"from"`
	To   string `json:"to"`
	Decl string `json:"decl"`
}

// TestReplaced is the payload of guard.test_replaced: the tests the round
// replaced, computed over the diff of the attempt, and the ones that moved.
type TestReplaced struct {
	Attempt int            `json:"attempt"`
	Round   int            `json:"round"`
	Files   []ReplacedFile `json:"files"`
	Moved   []MovedTest    `json:"moved"`
}

// PROpened is the payload of pr.opened.
type PROpened struct {
	Ref string `json:"ref"`
	URL string `json:"url"`
}

// Session event kinds, normalized by the runtime adapters (docs/contracts/events.md).
const (
	EventSessionStarted  = "session.started"
	EventSessionMessage  = "session.message"
	EventToolCall        = "tool.call"
	EventToolResult      = "tool.result"
	EventFileEdited      = "file.edited"
	EventCommandRun      = "command.run"
	EventMCPCall         = "mcp.call"
	EventGuardDenied     = "guard.denied"
	EventTurn            = "turn"
	EventCost            = "cost"
	EventSessionFinished = "session.finished"
)

// SummaryMax is the longest *_summary field (events.md).
const SummaryMax = 300

// SessionStarted is the payload of session.started.
type SessionStarted struct {
	Role           string `json:"role"`
	Harness        string `json:"harness"`
	Model          string `json:"model"`
	Attempt        int    `json:"attempt"`
	Round          int    `json:"round"`
	HarnessVersion string `json:"harness_version,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	// Argv is the frozen command line of the harness (the system prompt as its
	// hash), for the session manifest (docs/contracts/prompt.md).
	Argv []string `json:"argv,omitempty"`
	// BaseSHA is the commit the worktree of the session started from; the
	// supervisor adds it.
	BaseSHA string `json:"base_sha,omitempty"`
	// HarnessSessionRef and Manifest are added by the supervisor, which knows
	// the harness conversation and the prompt it sent.
	HarnessSessionRef string          `json:"harness_session_ref,omitempty"`
	Manifest          json.RawMessage `json:"manifest,omitempty"`
}

// SessionMessage is the payload of session.message.
type SessionMessage struct {
	Role string `json:"role"` // assistant | user
	Text string `json:"text"`
}

// ToolCall is the payload of tool.call.
type ToolCall struct {
	Tool         string `json:"tool"`
	InputSummary string `json:"input_summary"`
}

// ToolResult is the payload of tool.result.
type ToolResult struct {
	Tool          string `json:"tool"`
	OK            bool   `json:"ok"`
	OutputSummary string `json:"output_summary"`
	// DurationMS is the time between the tool_use line and the tool_result line.
	DurationMS int64 `json:"duration_ms,omitempty"`
}

// FileEdited is the payload of file.edited.
type FileEdited struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

// CommandRun is the payload of command.run.
type CommandRun struct {
	Command    string `json:"command"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

// Turn is the payload of turn: what one assistant message of the session used
// and the tools it called. Context is the input, cache read and cache written
// tokens of the turn: what the model read to answer it.
type Turn struct {
	N                   int        `json:"n"`
	InputTokens         int64      `json:"input_tokens"`
	CacheReadTokens     int64      `json:"cache_read_tokens"`
	CacheCreationTokens int64      `json:"cache_creation_tokens"`
	OutputTokens        int64      `json:"output_tokens"`
	Tools               []TurnTool `json:"tools"`
}

// Context is the tokens the model read in the turn.
func (t Turn) Context() int64 { return t.InputTokens + t.CacheReadTokens + t.CacheCreationTokens }

// TurnTool is a tool called in a turn and the size in bytes of its response;
// zero when the response did not arrive.
type TurnTool struct {
	Name  string `json:"name"`
	Bytes int    `json:"bytes"`
}

// Cost is the payload of cost.
type Cost struct {
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	CacheReadTokens     int64 `json:"cache_read_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_tokens"`
	Turns               int64 `json:"turns"`
	CostUSDMicros       int64 `json:"cost_usd_micros"`
	// Models is the usage per model (the main one and the subagents').
	Models []ModelUsage `json:"models"`
}

// ModelUsage is what one model consumed in a session.
type ModelUsage struct {
	Model               string `json:"model"`
	InputTokens         int64  `json:"input_tokens"`
	OutputTokens        int64  `json:"output_tokens"`
	CacheReadTokens     int64  `json:"cache_read_tokens"`
	CacheCreationTokens int64  `json:"cache_creation_tokens"`
	CostUSDMicros       int64  `json:"cost_usd_micros"`
}

// Tokens is the token count of a session in session.finished.
type Tokens struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheCreation int64 `json:"cache_creation"`
}

// SessionFinished is the payload of session.finished.
type SessionFinished struct {
	State         string `json:"state"`
	DurationMS    int64  `json:"duration_ms"`
	CostUSDMicros int64  `json:"cost_usd_micros"`
	Tokens        Tokens `json:"tokens"`
	Turns         int64  `json:"turns"`
	Cause         string `json:"cause,omitempty"`
	// Result is the result the session delivered and Kluzo accepted
	// (results.md), when it finished.
	Result json.RawMessage `json:"result,omitempty"`
}

// GuardDenied is the payload of guard.denied: a tool call the guard hook
// refused (ADR 0024, item 6).
type GuardDenied struct {
	Tool         string `json:"tool"`
	Rule         string `json:"rule"`
	Reason       string `json:"reason"`
	InputSummary string `json:"input_summary"`
}
