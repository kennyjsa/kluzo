package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// Report is kluzo report: the retrospective of a milestone, read from the
// journal (docs/product/features/F29-cli.md). It only reads, so it works with
// the workspace running or over.
type Report struct{ Host Host }

// ReportInput names the milestone.
type ReportInput = StatusInput

// Kinds of a return of a node (ReportReturn.Kind).
const (
	ReturnReview  = "review"  // the review sent the node back with findings
	ReturnGate    = "gate"    // a gate failed
	ReturnRebase  = "rebase"  // the integration failed (rebase conflict or red freshness gates)
	ReturnSession = "session" // a session did not deliver: the node blocked with its cause
	ReturnPause   = "pause"   // the node blocked because the workspace paused
	ReturnBlock   = "block"   // the node blocked for another reason
)

// ReportOutput is the JSON of kluzo report --json (F29).
type ReportOutput struct {
	Milestone       string  `json:"milestone"`
	Workspace       string  `json:"workspace"`
	State           string  `json:"state"`
	StartedAt       string  `json:"started_at"`
	EndedAt         string  `json:"ended_at"`
	DurationSeconds int64   `json:"duration_seconds"`
	CostUSD         float64 `json:"cost_usd"`
	BudgetUSD       float64 `json:"budget_usd"`
	// OriginalBudgetUSD is the budget of the plan; BudgetRaises each increase
	// that came with a resume, oldest first.
	OriginalBudgetUSD float64             `json:"original_budget_usd"`
	BudgetRaises      []ReportBudgetRaise `json:"budget_raises"`
	NodesByState      []ReportCount       `json:"nodes_by_state"`
	Nodes             []ReportNode        `json:"nodes"`
	Gates             []ReportGate        `json:"gates"`
	// Syncs are the times main entered the milestone branch, oldest first.
	Syncs []contracts.MilestoneSynced `json:"syncs"`
	// Tag is the tag put on the merge commit of the milestone; absent when
	// the plan has none or it is not done.
	Tag *contracts.MilestoneTagged `json:"tag,omitempty"`
	// DeletedBranches are the branches the closing deleted from the remote.
	DeletedBranches []string `json:"deleted_branches"`
	// Cost is the cost and context per role and model, and the dearest sessions.
	Cost ReportCost `json:"cost"`
	// Routing totals the router; absent when no node was routed.
	Routing *ReportRouting `json:"routing,omitempty"`
	// Failures are the failures by signature, the most frequent first.
	Failures []ReportFailure `json:"failures_by_signature"`
	// Decisions are the decisions the agents took, oldest first: those of
	// kluzo_decision and those of the decisions of kluzo_result, in one format.
	Decisions []ReportDecision `json:"decisions"`
	// MigratedFrom and MigratedTo are the schema versions of the journal and of
	// the binary when the report was read from a migrated copy of an older
	// journal; absent otherwise.
	MigratedFrom int `json:"migrated_from,omitempty"`
	MigratedTo   int `json:"migrated_to,omitempty"`
}

// ReportDecision is a decision of an agent: the issue of its node, the role
// that took it, and why.
type ReportDecision struct {
	Issue     string `json:"issue"`
	Role      string `json:"role,omitempty"`
	Title     string `json:"title"`
	Rationale string `json:"rationale"`
}

// ReportFailure is one failure signature: how many returns have it, in which
// nodes, and when it first and last happened. The returns of a journal written
// before the signatures have none and are not counted.
type ReportFailure struct {
	Signature contracts.FailureSignature `json:"signature"`
	Count     int                        `json:"count"`
	Nodes     []string                   `json:"nodes"`
	First     string                     `json:"first"`
	Last      string                     `json:"last"`
}

// ReportBudgetRaise is an increase of the budget of the milestone.
type ReportBudgetRaise struct {
	At      string  `json:"at"`
	By      string  `json:"by"`
	FromUSD float64 `json:"from_usd"`
	USD     float64 `json:"usd"`
}

// ReportCount is the number of nodes in a state.
type ReportCount struct {
	State string `json:"state"`
	Nodes int    `json:"nodes"`
}

// ReportNode is the retrospective of one node.
type ReportNode struct {
	Issue    string `json:"issue"`
	Title    string `json:"title"`
	State    string `json:"state"`
	Attempts int    `json:"attempts"`
	// Rounds are the review rounds of every attempt.
	Rounds  int            `json:"rounds"`
	Time    []ReportTime   `json:"time_in_state"`
	Returns []ReportReturn `json:"returns"`
	// Triage is what the triage table decided in each failure of the node, in
	// order: the rule that matched and the action it took.
	Triage []ReportTriage `json:"triage"`
	// QueueWarnings are the times the node waited for an area longer than
	// scheduler.queue_warn, oldest first.
	QueueWarnings []ReportQueueWarning `json:"queue_warnings"`
	// Cost is what the sessions of the node spent; ReworkCostUSD is the part
	// spent after the first attempt and the first round.
	Cost          ReportUsage `json:"cost"`
	ReworkCostUSD float64     `json:"rework_cost_usd"`
	// Turns are the turns of the sessions of the node; ToolCalls the tools
	// they called, from the turn events (zero for a journal without them).
	Turns     int64 `json:"turns"`
	ToolCalls int   `json:"tool_calls"`
	// Route compares the suggestion of the router with the outcome; absent
	// when the node was not routed.
	Route *ReportRoute `json:"route,omitempty"`
}

// ReportQueueWarning is one queue.warned of a node.
type ReportQueueWarning struct {
	At string `json:"at"`
	contracts.QueueWarned
}

// ReportTriage is one decision of the triage table.
type ReportTriage struct {
	At string `json:"at"`
	contracts.TriageDecided
}

// ReportTime is the time a node spent in a state; Reason is the reason of the
// block, for blocked.
type ReportTime struct {
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Seconds int64  `json:"seconds"`
}

// ReportReturn is one return of a node (a move back to work, or a block) with
// its classified cause.
type ReportReturn struct {
	At      string `json:"at"`
	From    string `json:"from"`
	To      string `json:"to"`
	Kind    string `json:"kind"`
	Attempt int    `json:"attempt"`
	Round   int    `json:"round"`
	// Findings are the ids of the findings of a review return.
	Findings []string `json:"findings,omitempty"`
	// Gates are the gates that failed in a gate return.
	Gates []string `json:"gates,omitempty"`
	// Cause is the cause of the session.finished before the return.
	Cause string `json:"cause,omitempty"`
	// Reason is the blocked reason of a block.
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Signature is the failure behind the return; absent in a journal that
	// has no signatures (the report shows n/d).
	Signature *contracts.FailureSignature `json:"signature,omitempty"`
}

// ReportGate is what the runs of a gate show.
type ReportGate struct {
	Gate            string  `json:"gate"`
	Runs            int     `json:"runs"`
	Passed          int     `json:"passed"`
	Failures        int     `json:"failures"`
	Findings        int     `json:"findings"`
	AvgSeconds      float64 `json:"avg_seconds"`
	finished        int
	totalDurationMS int64
}

// Execute reads the journal of the workspace, only for reading. A journal of
// an older schema is read from a migrated copy in a temporary directory: the
// original is never changed.
func (u Report) Execute(ctx context.Context, in ReportInput) (ReportOutput, error) {
	var from, to int
	tmp := ""
	defer func() {
		if tmp != "" {
			_ = os.RemoveAll(tmp)
		}
	}()
	openDB := func(ctx context.Context, path string) (*store.DB, error) {
		db, err := store.OpenReadOnly(ctx, path)
		var se *store.SchemaError
		if !errors.As(err, &se) || se.Future() {
			return db, err
		}
		if tmp, err = os.MkdirTemp("", "kluzo-report-"); err != nil {
			return nil, err
		}
		copied := filepath.Join(tmp, "state.db")
		if err := store.CopyTo(ctx, path, copied); err != nil {
			return nil, err
		}
		from, to = se.Current, se.Latest
		return store.Open(ctx, copied)
	}
	o, err := openWith(ctx, u.Host.fill(), in.ConfigDir, in.Milestone, openDB)
	if err != nil {
		return ReportOutput{}, err
	}
	defer func() { _ = o.db.Close() }()
	events, err := o.db.Events(ctx, 0, 0)
	if err != nil {
		return ReportOutput{}, err
	}
	out, err := buildReport(in.Milestone, o.snap, events)
	out.MigratedFrom, out.MigratedTo = from, to
	return out, err
}

// findingID finds the ids in the detail of a review return ("F1 major at …").
var findingID = regexp.MustCompile(`(F\d+) \w+ at `)

// stay is the time between two transitions of a node.
type stay struct {
	state, reason string
	since         time.Time
}

func buildReport(milestone string, snap store.Snapshot, events []store.Event) (ReportOutput, error) {
	w := snap.Workspace
	out := ReportOutput{Milestone: milestone, Workspace: w.ID, State: string(w.State),
		CostUSD: config.USD(w.CostUSDMicros), BudgetUSD: config.USD(w.BudgetUSDMicros),
		OriginalBudgetUSD: config.USD(w.BudgetUSDMicros), BudgetRaises: []ReportBudgetRaise{},
		NodesByState: []ReportCount{}, Nodes: []ReportNode{}, Gates: []ReportGate{}, Syncs: []contracts.MilestoneSynced{}, DeletedBranches: []string{}, Failures: []ReportFailure{}, Decisions: []ReportDecision{}}
	var start, end time.Time
	if len(events) > 0 {
		start, end = events[0].TS, events[len(events)-1].TS
	}
	for _, e := range events {
		if e.Kind == contracts.EventPlanApproved {
			start = e.TS
			break
		}
	}
	for _, e := range events {
		if e.Kind != contracts.EventBudgetRaised {
			continue
		}
		var p contracts.BudgetRaised
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return out, fmt.Errorf("event %s: %w", e.ID, err)
		}
		if len(out.BudgetRaises) == 0 {
			out.OriginalBudgetUSD = config.USD(p.FromUSDMicros)
		}
		out.BudgetRaises = append(out.BudgetRaises, ReportBudgetRaise{At: formatReportTS(e.TS), By: p.By, FromUSD: config.USD(p.FromUSDMicros), USD: config.USD(p.USDMicros)})
	}
	out.StartedAt, out.EndedAt, out.DurationSeconds = formatReportTS(start), formatReportTS(end), int64(end.Sub(start).Seconds())

	counts := map[string]int{}
	for _, n := range snap.Nodes {
		counts[string(n.State)]++
	}
	for _, s := range core.NodeStates {
		if counts[string(s)] > 0 {
			out.NodesByState = append(out.NodesByState, ReportCount{State: string(s), Nodes: counts[string(s)]})
		}
	}
	for _, n := range snap.Nodes {
		rn, err := nodeReport(n, events, end)
		if err != nil {
			return out, err
		}
		out.Nodes = append(out.Nodes, rn)
	}
	sort.SliceStable(out.Nodes, func(i, j int) bool { return issueLess(out.Nodes[i].Issue, out.Nodes[j].Issue) })
	out.Failures = failureReport(out.Nodes)
	decisions, err := store.Decisions(events)
	if err != nil {
		return out, err
	}
	for _, d := range decisions {
		n, err := snap.Node(d.NodeID)
		if err != nil {
			return out, err
		}
		out.Decisions = append(out.Decisions, ReportDecision{Issue: n.IssueRef, Role: d.Role, Title: d.Title, Rationale: d.Rationale})
	}
	if out.Gates, err = gateReport(snap.GateRuns, events); err != nil {
		return out, err
	}
	if out.Syncs, err = store.MilestoneSyncs(events); err != nil {
		return out, err
	}
	if out.Syncs == nil {
		out.Syncs = []contracts.MilestoneSynced{}
	}
	tag, deleted, err := store.MilestoneClosing(events)
	if err != nil {
		return out, err
	}
	out.Tag = tag
	out.DeletedBranches = append(out.DeletedBranches, deleted...)
	if err := addCost(&out, snap, events); err != nil {
		return out, err
	}
	return out, addRouting(&out, snap, events)
}

func formatReportTS(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// issueLess orders issue refs by number when both are numbers.
func issueLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// nodeReport reads the transitions of one node: the time in each state and
// the cause of each return.
func nodeReport(n store.NodeRow, events []store.Event, end time.Time) (ReportNode, error) {
	rn := ReportNode{Issue: n.IssueRef, Title: n.Title, State: string(n.State), Attempts: n.Attempt, Time: []ReportTime{}, Returns: []ReportReturn{}, Triage: []ReportTriage{}, QueueWarnings: []ReportQueueWarning{}}
	var cur stay
	spent := map[[2]string]int64{}
	var order [][2]string
	leave := func(at time.Time) {
		if cur.state == "" || cur.state == string(core.NodeFailed) || cur.state == string(core.NodeCancelled) || cur.state == string(core.NodeIntegrated) {
			return
		}
		k := [2]string{cur.state, cur.reason}
		if _, ok := spent[k]; !ok {
			order = append(order, k)
		}
		spent[k] += int64(at.Sub(cur.since).Seconds())
	}
	var lastCause string
	var failedGates []string
	for _, e := range events {
		if e.NodeID != n.ID {
			continue
		}
		switch e.Kind {
		case contracts.EventNodeAdded:
			cur = stay{state: string(core.NodePlanned), since: e.TS}
		case contracts.EventSessionFinished:
			var p contracts.SessionFinished
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return rn, fmt.Errorf("event %s: %w", e.ID, err)
			}
			if p.Cause != "" {
				lastCause = p.Cause
			}
		case contracts.EventTriageDecided:
			var p contracts.TriageDecided
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return rn, fmt.Errorf("event %s: %w", e.ID, err)
			}
			rn.Triage = append(rn.Triage, ReportTriage{At: formatReportTS(e.TS), TriageDecided: p})
		case contracts.EventQueueWarned:
			var p contracts.QueueWarned
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return rn, fmt.Errorf("event %s: %w", e.ID, err)
			}
			rn.QueueWarnings = append(rn.QueueWarnings, ReportQueueWarning{At: formatReportTS(e.TS), QueueWarned: p})
		case contracts.EventGateFinished:
			var p contracts.GateRun
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return rn, fmt.Errorf("event %s: %w", e.ID, err)
			}
			if p.State != ports.GatePassed && !contains(failedGates, p.Gate) {
				failedGates = append(failedGates, p.Gate)
			}
		case contracts.EventNodeTransition:
			var p contracts.NodeTransition
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return rn, fmt.Errorf("event %s: %w", e.ID, err)
			}
			leave(e.TS)
			if p.From == string(core.NodeInReview) && p.To != string(core.NodeBlocked) {
				rn.Rounds++
			}
			if r, ok := classify(e.TS, p, lastCause, failedGates); ok {
				rn.Returns = append(rn.Returns, r)
			}
			cur = stay{state: p.To, since: e.TS}
			if p.To == string(core.NodeBlocked) {
				cur.reason = p.BlockedReason
			}
			lastCause, failedGates = "", nil
		}
	}
	leave(end)
	for _, k := range order {
		rn.Time = append(rn.Time, ReportTime{State: k[0], Reason: k[1], Seconds: spent[k]})
	}
	return rn, nil
}

// classify says why a transition is a return: a move back to running, or a
// block. Other transitions are the normal flow.
func classify(at time.Time, p contracts.NodeTransition, cause string, gates []string) (ReportReturn, bool) {
	r := ReportReturn{At: formatReportTS(at), From: p.From, To: p.To, Attempt: p.Attempt, Round: p.Round, Detail: p.Detail, Signature: p.Signature}
	switch {
	case p.To == string(core.NodeBlocked):
		r.Reason, r.Cause = p.BlockedReason, cause
		switch {
		case cause != "":
			r.Kind = ReturnSession
		case p.BlockedReason == string(core.BlockedPaused):
			r.Kind = ReturnPause
		default:
			r.Kind = ReturnBlock
		}
	case p.To != string(core.NodeRunning):
		return r, false
	case p.From == string(core.NodeInReview):
		r.Kind = ReturnReview
		for _, m := range findingID.FindAllStringSubmatch(p.Detail, -1) {
			r.Findings = append(r.Findings, m[1])
		}
	case p.From == string(core.NodeGating):
		r.Kind, r.Gates = ReturnGate, gates
	case p.From == string(core.NodeIntegrating):
		r.Kind = ReturnRebase
	default:
		return r, false
	}
	return r, true
}

// failureReport groups the returns that have a signature, the most frequent
// group first. The nodes are in report order and the returns in journal
// order, so the first and last occurrences are the first and last seen.
func failureReport(nodes []ReportNode) []ReportFailure {
	out := []ReportFailure{}
	at := map[contracts.FailureSignature]int{}
	for _, n := range nodes {
		for _, r := range n.Returns {
			if r.Signature == nil {
				continue
			}
			i, ok := at[*r.Signature]
			if !ok {
				i = len(out)
				at[*r.Signature] = i
				out = append(out, ReportFailure{Signature: *r.Signature, Nodes: []string{}, First: r.At, Last: r.At})
			}
			f := &out[i]
			f.Count++
			if !contains(f.Nodes, n.Issue) {
				f.Nodes = append(f.Nodes, n.Issue)
			}
			f.First, f.Last = min(f.First, r.At), max(f.Last, r.At)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// gateReport sums the runs of each gate, in order of first appearance: the
// ones that passed, the ones that did not, and the findings they reported.
func gateReport(runs []store.GateRunRow, events []store.Event) ([]ReportGate, error) {
	out := []ReportGate{}
	at := map[string]int{}
	for _, r := range runs {
		i, ok := at[r.Gate]
		if !ok {
			i = len(out)
			at[r.Gate] = i
			out = append(out, ReportGate{Gate: r.Gate})
		}
		g := &out[i]
		g.Runs++
		if r.FinishedAt == "" {
			continue
		}
		switch r.State {
		case ports.GatePassed:
			g.Passed++
		case "interrupted":
		default:
			g.Failures++
		}
		s, err := time.Parse(time.RFC3339, r.StartedAt)
		if err != nil {
			return nil, fmt.Errorf("gate run %s: %w", r.ID, err)
		}
		f, err := time.Parse(time.RFC3339, r.FinishedAt)
		if err != nil {
			return nil, fmt.Errorf("gate run %s: %w", r.ID, err)
		}
		g.finished++
		g.totalDurationMS += f.Sub(s).Milliseconds()
	}
	for _, e := range events {
		if e.Kind != contracts.EventGateFinished {
			continue
		}
		var p contracts.GateRun
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, fmt.Errorf("event %s: %w", e.ID, err)
		}
		if i, ok := at[p.Gate]; ok {
			out[i].Findings += p.Findings
		}
	}
	for i := range out {
		if out[i].finished > 0 {
			out[i].AvgSeconds = float64(out[i].totalDurationMS) / float64(out[i].finished) / 1000
		}
	}
	return out, nil
}
