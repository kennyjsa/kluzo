package supervisor_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/mcp"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/prompt"
	"github.com/kennyjsa/kluzo/internal/store"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// Each session is a row of sessions, and its session.started carries the
// harness conversation and the manifest of the prompt it got.
func TestSessionsAndManifest(t *testing.T) {
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	e.drain()
	snap, err := e.db.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Sessions) != 2 {
		t.Fatalf("sessions = %+v", snap.Sessions)
	}
	for _, s := range snap.Sessions {
		if s.NodeID != e.node || s.State != "finished" || s.HarnessRef == "" || s.CostUSDMicros != 10_000 || len(s.Result) == 0 || s.FinishedAt == "" {
			t.Errorf("session %+v", s)
		}
	}
	if roles := snap.Sessions[0].Role + "," + snap.Sessions[1].Role; roles != "implementer,reviewer" {
		t.Errorf("roles = %s", roles)
	}
	for _, ev := range e.events(contracts.EventSessionStarted) {
		var p contracts.SessionStarted
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatal(err)
		}
		var m prompt.Manifest
		if err := json.Unmarshal(p.Manifest, &m); err != nil {
			t.Fatalf("manifest of %s: %v", ev.SessionID, err)
		}
		if p.HarnessSessionRef == "" || len(p.BaseSHA) != 40 || m.Protocol != contracts.ProtocolVersion || m.Harness != "script" || m.KluzoVersion != "test" ||
			!strings.HasPrefix(m.Segments.Task, "sha256:") || m.ProjectRules["AGENTS.md"] == nil || m.Limits.Findings == 0 ||
			m.Sizes.Protocol == 0 || m.Sizes.Role == 0 || m.Sizes.Task == 0 {
			t.Errorf("session.started of %s: ref %q, manifest %+v", ev.SessionID, p.HarnessSessionRef, m)
		}
	}
	for _, ss := range snap.Sessions {
		b, err := os.ReadFile(filepath.Join(e.dir, "ws", "logs", "sessions", ss.ID+".1.prompt.md"))
		if err != nil || !strings.Contains(string(b), "## Deliver") {
			t.Errorf("prompt log of %s: %v", ss.ID, err)
		}
	}
	if n, _ := e.nodeRow(); n.CostUSDMicros != 20_000 {
		t.Errorf("node cost = %d", n.CostUSDMicros)
	}
	if snap.Workspace.CostUSDMicros != 20_000 {
		t.Errorf("workspace cost = %d", snap.Workspace.CostUSDMicros)
	}
}

// The cost of a session is in the journal before the decision on it: Kluzo
// stopping between the two keeps the cost of the session that ran, and the
// session that runs again adds its own.
func TestSessionCostSurvivesAStopBeforeTheDecision(t *testing.T) {
	e := newEnv(t, impl(implemented()), impl(implemented()), rev(reviewed(true, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	e.runtime.waited = func() { cancel() }
	for i := 0; i < 20 && ctx.Err() == nil; i++ {
		if _, err := e.sup.Step(ctx); err != nil && ctx.Err() == nil {
			t.Fatal(err)
		}
	}
	if ctx.Err() == nil {
		t.Fatal("the session did not run")
	}
	if n, r := e.nodeRow(); n.CostUSDMicros != 10_000 || r.Head != "" {
		t.Fatalf("after the stop: cost %d, head %q (no decision expected)", n.CostUSDMicros, r.Head)
	}
	e.runtime.mu.Lock()
	e.runtime.waited = nil
	e.runtime.mu.Unlock()
	e.drain()
	n, _ := e.nodeRow()
	if n.State != core.NodeIntegrated || n.CostUSDMicros != 30_000 {
		t.Errorf("node %s, cost %d, want integrated with 3 sessions paid", n.State, n.CostUSDMicros)
	}
	snap, _ := e.db.Snapshot(context.Background())
	if len(snap.Sessions) != 2 || snap.Sessions[0].CostUSDMicros != 20_000 {
		t.Errorf("sessions = %+v (the implementer's ran twice)", snap.Sessions)
	}
}

// The milestone budget alert goes out once, when the cost of the workspace
// crosses budgets.milestone.usd × alert_at (US$ 60 × 1.1 by default).
func TestMilestoneBudgetAlert(t *testing.T) {
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	gen := ids.NewGenerator(rand.Reader)
	id, _ := gen.New(ids.Event, epoch)
	spent, _ := json.Marshal(contracts.SessionFinished{State: "finished", CostUSDMicros: 65_995_000})
	if err := e.db.Tx(context.Background(), func(x *store.Tx) error {
		_, err := x.Append(store.Event{Header: store.Header{ID: id, TS: epoch}, Kind: contracts.EventSessionFinished, SessionID: "ss_earlier", Payload: spent})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.drain()
	alerts := e.events(contracts.EventBudgetAlert)
	if len(alerts) != 1 {
		t.Fatalf("budget alerts = %d, want 1", len(alerts))
	}
	var a contracts.BudgetAlert
	_ = json.Unmarshal(alerts[0].Payload, &a)
	if a != (contracts.BudgetAlert{Scope: contracts.BudgetScopeMilestone, SpentUSDMicros: 66_005_000, LimitUSDMicros: 60_000_000}) {
		t.Errorf("alert = %+v", a)
	}
	found := false
	for _, n := range e.notifier.Sent() {
		found = found || strings.Contains(n.Title, "Milestone budget alert")
	}
	if !found {
		t.Errorf("notifications = %+v", e.notifier.Sent())
	}
}

// pauseDuring steps the supervisor until it ran the scripted session, and
// pauses the workspace from another process (kluzo pause opens the journal
// on its own) once the session started. The steps go on until the supervisor
// settled the session, which runs in a goroutine.
func (e *env) pauseDuring() {
	e.t.Helper()
	started := make(chan struct{}, 1)
	e.runtime.announce = func() { signal(started) }
	done := make(chan error, 1)
	go func() {
		for busy := true; busy || len(e.runtime.Calls()) == 0; {
			var err error
			if busy, err = e.sup.Step(context.Background()); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	receive(e.t, started, "the session to start")
	other := openDB(e.t, filepath.Join(e.dir, "state.db"))
	if err := supervisor.MoveWorkspace(context.Background(), other, ids.NewGenerator(rand.Reader), clock.NewManual(epoch), core.TriggerPause); err != nil {
		e.t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			e.t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		e.t.Fatal("timed out waiting for the session to be cancelled")
	}
	e.runtime.announce = nil
}

// pendingSessions counts the session effects still to run.
func (e *env) pendingSessions() int {
	e.t.Helper()
	pending, err := e.db.PendingEffects(context.Background(), time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 100)
	if err != nil {
		e.t.Fatal(err)
	}
	n := 0
	for _, f := range pending {
		if f.Kind == string(core.EffectSession) {
			n++
		}
	}
	return n
}

// kluzo pause from another process while a session runs: the supervisor,
// waiting for the session, reads the state again, cancels the session and
// leaves the node where it was, with the session queued again; the resume
// runs it, as a new effect that did not use up the retries of the step, and
// the milestone goes on (state-machine.md, Q61).
func TestPauseFromAnotherProcessCancelsTheSession(t *testing.T) {
	e := newEnv(t, step{role: core.RoleImplementer, hang: true}, impl(implemented()), rev(reviewed(true, nil)))
	e.pauseDuring()
	n, _ := e.nodeRow()
	if n.State != core.NodeRunning || n.Attempt != 1 || e.pendingSessions() != 1 || len(e.runtime.Calls()) != 1 {
		t.Fatalf("after the pause: node %s attempt %d, session effects pending %d, sessions %d; moves %v", n.State, n.Attempt, e.pendingSessions(), len(e.runtime.Calls()), e.moves())
	}
	if err := supervisor.MoveWorkspace(context.Background(), e.db, ids.NewGenerator(rand.Reader), e.clock, core.TriggerResume); err != nil {
		t.Fatal(err)
	}
	e.drain()
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated || n.Attempt != 1 {
		t.Fatalf("after the resume: node %s attempt %d; moves %v", n.State, n.Attempt, e.moves())
	}
	calls := e.runtime.Calls()
	if len(calls) != 3 || calls[1].role != core.RoleImplementer || calls[1].resume || calls[1].counter != 0 {
		t.Errorf("sessions %+v", calls)
	}
}

// A session that tampered with the repository and is then stopped by the
// pause still fails the node: the post-session check runs first.
func TestPausedSessionStillChecksTampering(t *testing.T) {
	e := newEnv(t, step{role: core.RoleImplementer, hang: true, tamper: true})
	e.pauseDuring()
	if n, _ := e.nodeRow(); n.State != core.NodeFailed || e.pendingSessions() != 0 {
		t.Fatalf("node %s, session effects pending %d; moves %v", n.State, e.pendingSessions(), e.moves())
	}
}

// signal sends on c without blocking.
func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// receive waits for c, at most 30 s of real time.
func receive(t *testing.T, c chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// The references of kluzo.yaml and then those of the role reach the Focus of
// a dispatched session: path and note, never the content of the files.
func TestSessionFocusListsTheReferences(t *testing.T) {
	e := newEnvWith(t, envOpts{prepare: func(repo string) {
		cfg := filepath.Join(repo, ".kluzo", "kluzo.yaml")
		raw, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		general := "\nreferences:\n  - { path: \"docs/contracts/\", note: \"contracts rule\" }\n  - { path: \"docs/architecture/packages.md\" }\n"
		if err := os.WriteFile(cfg, append(raw, general...), 0o644); err != nil {
			t.Fatal(err)
		}
		role := filepath.Join(repo, ".kluzo", "roles", "implementer.md")
		raw, err = os.ReadFile(role)
		if err != nil {
			t.Fatal(err)
		}
		withRole := strings.Replace(string(raw), "\nmcp:", "\nreferences: [{ path: \"docs/development.md\", note: \"Definition of Done\" }]\nmcp:", 1)
		if err := os.WriteFile(role, []byte(withRole), 0o644); err != nil {
			t.Fatal(err)
		}
	}}, impl(implemented()), rev(reviewed(true, nil)))
	e.drain()
	calls := e.runtime.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d calls", len(calls))
	}
	want := "recommended reading, read on demand → docs/contracts/ (contracts rule), docs/architecture/packages.md, docs/development.md (Definition of Done)"
	if !strings.Contains(calls[0].prompt, want) {
		t.Errorf("the prompt of the implementer misses %q:\n%s", want, calls[0].prompt)
	}
	if strings.Contains(calls[1].prompt, "docs/development.md") || !strings.Contains(calls[1].prompt, "docs/contracts/ (contracts rule), docs/architecture/packages.md") {
		t.Errorf("the reviewer gets the general references only:\n%s", calls[1].prompt)
	}
}

// AC1, AC3: a real node of the fake serves kluzo_context to a role that
// declares it, with the node's data in the untrusted envelope, and the call
// is in the journal.
func TestSessionServesKluzoContext(t *testing.T) {
	answer := make(chan string, 1)
	first := impl(implemented())
	first.context = answer
	e := newEnvWith(t, envOpts{prepare: func(repo string) {
		role := filepath.Join(repo, ".kluzo", "roles", "implementer.md")
		raw, err := os.ReadFile(role)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(role, []byte(strings.Replace(string(raw), "mcp: [kluzo_result]", "mcp: [kluzo_result, kluzo_context]", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}}, first, rev(reviewed(true, nil)))
	e.drain()

	var got struct {
		Workspace struct{ Milestone, Branch string }
		Node      struct {
			Issue      string
			Title      map[string]string
			Acceptance []map[string]string
			Attempt    int
		}
		Neighbors map[string][]any
		Budget    struct {
			USD int64 `json:"remaining_usd_micros"`
		}
	}
	if err := json.Unmarshal([]byte(<-answer), &got); err != nil {
		t.Fatal(err)
	}
	if got.Workspace.Milestone != "v1" || got.Workspace.Branch != "milestone/v1" || got.Node.Issue != e.issue || got.Node.Attempt != 1 {
		t.Errorf("context = %+v", got)
	}
	if got.Node.Title["trust"] != "untrusted" || len(got.Node.Acceptance) != 1 || got.Node.Acceptance[0]["trust"] != "untrusted" || !strings.Contains(got.Node.Acceptance[0]["text"], "AC1") {
		t.Errorf("node = %+v, want the envelope", got.Node)
	}
	if got.Neighbors["blocked_by"] == nil || got.Budget.USD <= 0 {
		t.Errorf("neighbors %v budget %d", got.Neighbors, got.Budget.USD)
	}
	var found bool
	for _, ev := range e.events(contracts.EventMCPCall) {
		found = found || strings.Contains(string(ev.Payload), mcp.ToolContext)
	}
	if !found {
		t.Error("no mcp.call for kluzo_context in the journal")
	}
}

// withTool declares an MCP tool in the implementer role of the repository.
func withTool(tool string) func(repo string) {
	return func(repo string) {
		role := filepath.Join(repo, ".kluzo", "roles", "implementer.md")
		raw, err := os.ReadFile(role)
		if err != nil {
			panic(err)
		}
		if err := os.WriteFile(role, []byte(strings.Replace(string(raw), "mcp: [kluzo_result]", "mcp: [kluzo_result, "+tool+"]", 1)), 0o644); err != nil {
			panic(err)
		}
	}
}

// issueCount is how many issues the tracker holds in the milestone.
func (e *env) issueCount() int {
	e.t.Helper()
	is, err := e.tracker.MilestoneIssues(context.Background(), "1")
	if err != nil {
		e.t.Fatal(err)
	}
	return len(is)
}

// AC1, AC3: a non-blocking proposal is stored as pending, with the id it was
// answered with, and the session goes on to its result; no issue is created.
func TestProposeNodeNonBlockingKeepsTheSessionGoing(t *testing.T) {
	first := impl(implemented())
	first.propose = []map[string]any{{"kind": "new_node", "title": "Idempotency", "why": "Redeliveries duplicate payments.", "areas": []string{"payments"}}}
	e := newEnvWith(t, envOpts{prepare: withTool(mcp.ToolPropose)}, first, rev(reviewed(true, nil)))
	before := e.issueCount()
	e.drain()

	ps, err := e.db.Proposals(context.Background())
	if err != nil || len(ps) != 1 {
		t.Fatalf("proposals %+v, err %v", ps, err)
	}
	if p := ps[0]; p.Kind != mcp.ProposeNewNode || p.State != contracts.ProposalPending || p.Blocking || p.Node != e.node || !strings.Contains(string(p.Payload), "Idempotency") {
		t.Errorf("proposal = %+v", p)
	}
	if st := e.nodeState(e.node); st == core.NodeBlocked {
		t.Errorf("node %s: a non-blocking proposal blocked it", st)
	}
	if _, r := e.nodeRow(); r.Report == nil {
		t.Error("the implementer's result was not accepted")
	}
	if got := e.issueCount(); got != before {
		t.Errorf("issues %d, want %d: nothing is created before the approval", got, before)
	}
}

// AC2, AC3: a blocking proposal ends the session cleanly: the node is blocked
// for the proposal, with no triage and no retry, and nothing is created.
func TestProposeNodeBlockingBlocksTheNode(t *testing.T) {
	first := impl()
	first.propose = []map[string]any{{"kind": "split", "title": "Too big", "why": "Two concerns.", "blocking": true,
		"subtasks_as_nodes": []any{map[string]any{"title": "a"}, map[string]any{"title": "b"}}}}
	e := newEnvWith(t, envOpts{prepare: withTool(mcp.ToolPropose)}, first)
	before := e.issueCount()
	e.drain()

	n, _ := e.nodeRow()
	if n.State != core.NodeBlocked || n.BlockedReason != core.BlockedProposal {
		t.Fatalf("node %s (%s), want blocked for a proposal", n.State, n.BlockedReason)
	}
	ps, _ := e.db.Proposals(context.Background())
	if len(ps) != 1 || ps[0].Kind != mcp.ProposeSplit || !ps[0].Blocking || ps[0].State != contracts.ProposalPending {
		t.Fatalf("proposals %+v", ps)
	}
	if got := len(e.runtime.Calls()); got != 1 {
		t.Errorf("%d sessions ran, want 1: the session ended cleanly, without a retry", got)
	}
	if len(e.events(contracts.EventTriageDecided)) != 0 {
		t.Error("the blocked session went through triage")
	}
	if got := e.issueCount(); got != before {
		t.Errorf("issues %d, want %d: nothing is created before the approval", got, before)
	}
}

// AC1, AC3: kluzo_ask records question.asked and posts one comment on the
// issue with the question, why, options, the redacted code and how to answer;
// a non-blocking question lets the session go on to its result.
func TestAskNonBlockingEscalatesAndKeepsTheSessionGoing(t *testing.T) {
	first := impl(implemented())
	first.files = maps.Clone(work)
	first.files["acl.go"] = "package acl\n\nvar token = \"ghp_" + strings.Repeat("a", 36) + "\"\n"
	first.ask = []map[string]any{{"question": "Can a professional see another's agenda?", "why": "The criteria do not say.",
		"options": []string{"No", "Yes, same clinic"}, "snippet": map[string]any{"file": "acl.go", "start": 1, "end": 3}}}
	e := newEnvWith(t, envOpts{prepare: withTool(mcp.ToolAsk)}, first, rev(reviewed(true, nil)))
	e.drain()

	evs := e.events(contracts.EventQuestionAsked)
	if len(evs) != 1 || evs[0].NodeID != e.node {
		t.Fatalf("question.asked events %+v", evs)
	}
	var asked contracts.QuestionAsked
	if err := json.Unmarshal(evs[0].Payload, &asked); err != nil || asked.Blocking || asked.Snippet == nil {
		t.Fatalf("payload %s, err %v", evs[0].Payload, err)
	}
	var posted []string
	for _, c := range e.comments() {
		if strings.Contains(c, "question `"+asked.QuestionID+"`") {
			posted = append(posted, c)
		}
	}
	if len(posted) != 1 {
		t.Fatalf("%d question comments, want 1: %q", len(posted), e.comments())
	}
	for _, want := range []string{"Can a professional see another's agenda?", "The criteria do not say.", "2. Yes, same clinic", "`acl.go` lines 1-3", "package acl", "/kluzo answer " + asked.QuestionID} {
		if !strings.Contains(posted[0], want) {
			t.Errorf("comment lacks %q:\n%s", want, posted[0])
		}
	}
	if strings.Contains(posted[0], "ghp_") {
		t.Errorf("the quoted code was not redacted:\n%s", posted[0])
	}
	if st := e.nodeState(e.node); st == core.NodeBlocked {
		t.Errorf("node %s: a non-blocking question blocked it: %q", st, e.comments())
	}
	if _, r := e.nodeRow(); r.Report == nil {
		t.Error("the implementer's result was not accepted")
	}
}

// AC1: kluzo_decision journals decision.recorded with the node, the role, the
// title and the rationale, and the session goes on to its result.
func TestDecisionIsJournaledAndKeepsTheSessionGoing(t *testing.T) {
	first := impl(implemented())
	first.decide = []map[string]any{{"title": "UTC in the database", "rationale": "Convert at the edge."}}
	e := newEnvWith(t, envOpts{prepare: withTool(mcp.ToolDecision)}, first, rev(reviewed(true, nil)))
	e.drain()

	evs := e.events(contracts.EventDecisionRecorded)
	if len(evs) != 1 || evs[0].NodeID != e.node || evs[0].SessionID == "" {
		t.Fatalf("decision.recorded events %+v", evs)
	}
	var got contracts.DecisionRecorded
	if err := json.Unmarshal(evs[0].Payload, &got); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.DecisionID, "dc_") || got.Author != "implementer" || got.Title != "UTC in the database" || got.Rationale != "Convert at the edge." {
		t.Errorf("payload %+v", got)
	}
	if _, r := e.nodeRow(); r.Report == nil {
		t.Error("the implementer's result was not accepted")
	}
}

// AC2, AC3: a blocking question ends the session cleanly: the node is blocked
// for the question, with no triage and no retry, the harness conversation is
// kept for the Resume and the comment is on the issue.
func TestAskBlockingBlocksTheNodeAndKeepsTheConversation(t *testing.T) {
	first := impl()
	first.ask = []map[string]any{{"question": "Which clinic scope?", "why": "Undefined.", "blocking": true}}
	e := newEnvWith(t, envOpts{prepare: withTool(mcp.ToolAsk)}, first)
	e.drain()

	n, r := e.nodeRow()
	if n.State != core.NodeBlocked || n.BlockedReason != core.BlockedQuestion {
		t.Fatalf("node %s (%s), want blocked for a question", n.State, n.BlockedReason)
	}
	if r.Implementer == nil || r.Implementer.Ref == "" {
		t.Errorf("the conversation was not kept for the Resume: %+v", r.Implementer)
	}
	if got := len(e.runtime.Calls()); got != 1 {
		t.Errorf("%d sessions ran, want 1: the session ended cleanly, without a retry", got)
	}
	if len(e.events(contracts.EventTriageDecided)) != 0 {
		t.Error("the blocked session went through triage")
	}
	if len(e.events(contracts.EventQuestionAsked)) != 1 || !slices.ContainsFunc(e.comments(), func(c string) bool { return strings.Contains(c, "Which clinic scope?") }) {
		t.Errorf("question.asked %d, comments %q", len(e.events(contracts.EventQuestionAsked)), e.comments())
	}
}

// AC1, AC2, AC3: of two nodes at work together, the second sees the first in
// kluzo_changes after the first is integrated and not before; the commit it
// was born at stays the same, the tip moves, and symbols are empty without a
// CodeMapper.
func TestChangesShowsWhatWasIntegratedSinceDispatch(t *testing.T) {
	e, before, after := twoNodesAsk(t, nil)
	b, a := parseChanges(t, before), parseChanges(t, after)
	if len(b.Since) != 40 || b.Tip != b.Since || len(b.Integrated) != 0 || b.Active == nil {
		t.Errorf("before the integration: %+v", b)
	}
	if a.Since != b.Since || a.Tip == a.Since || len(a.Integrated) != 1 {
		t.Fatalf("after the integration: %+v", a)
	}
	got := a.Integrated[0]
	if got.Issue != e.issue || got.Title != "Agenda API" || len(got.Files) == 0 || got.Symbols == nil || len(got.Symbols) != 0 ||
		got.Summary["trust"] != "untrusted" || got.Summary["source"] != "node-result:"+e.issue || got.Summary["text"] != "done" {
		t.Errorf("integrated = %+v", got)
	}
}

// symbolIndex is a code index whose Find answers the same symbols at any tip.
type symbolIndex struct {
	ports.CodeMapper
	symbols []ports.Symbol
}

func (symbolIndex) Update(context.Context, string) error { return nil }

func (m symbolIndex) Find(context.Context, ports.FindQuery) ([]ports.Symbol, error) {
	return m.symbols, nil
}

// AC1, AC2: with a CodeMapper, symbols are those of the files the integrated
// node changed, and none of other files.
func TestChangesListsTheSymbolsOfTheIntegratedFiles(t *testing.T) {
	index := symbolIndex{symbols: []ports.Symbol{{Symbol: "agenda.Book", Path: "agenda.go"}, {Symbol: "billing.Charge", Path: "billing.go"}}}
	_, _, after := twoNodesAsk(t, index)
	if got := parseChanges(t, after).Integrated; len(got) != 1 || !slices.Equal(got[0].Symbols, []string{"agenda.Book"}) {
		t.Errorf("integrated = %+v, want only agenda.Book", got)
	}
}

type changesAnswer struct {
	Since, Tip string
	Integrated []struct {
		Issue, Title string
		Files        []string
		Symbols      []string
		Summary      map[string]string
	}
	Active []any `json:"active_in_my_areas"`
}

func parseChanges(t *testing.T, raw string) changesAnswer {
	t.Helper()
	var c changesAnswer
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// twoNodesAsk runs two nodes together; the second asks kluzo_changes once at
// the start and once after the first is integrated, and the answers are
// returned.
func twoNodesAsk(t *testing.T, index ports.CodeMapper) (e *env, before, after string) {
	t.Helper()
	e = newEnvWith(t, envOpts{codeMap: index, prepare: func(repo string) { maxParallel(t, repo, "2"); withTool(mcp.ToolChanges)(repo) }})
	node := e.addNode("Settings", "ui")
	secondRef := "2"
	asked1, asked2, gate := make(chan string, 1), make(chan string, 1), make(chan struct{})
	step1 := impl(implemented())
	step1.changes = func(spec ports.SessionSpec, ask func() string) {
		if filepath.Base(spec.Workdir) != secondRef {
			return
		}
		asked1 <- ask()
		<-gate
		asked2 <- ask()
	}
	e.runtime.byRole = map[string]step{core.RoleImplementer: step1, core.RoleReviewer: rev(reviewed(true, nil))}

	e.stepUntil("the first node integrated", func() bool { return e.nodeState(e.node) == core.NodeIntegrated }, nil)
	close(gate)
	e.drain()
	if s := e.nodeState(node); s != core.NodeIntegrated {
		t.Fatalf("second node is %s", s)
	}

	return e, <-asked1, <-asked2
}

// AC1, AC2, AC3: the frozen copies of context: reach the session as extra
// directories, the Focus lists them with their notes, and the manifest of the
// prompt carries the bytes of each.
func TestSessionGetsTheExternalContextAsDirectories(t *testing.T) {
	var guide, specs string
	e := newEnvWith(t, envOpts{prepare: func(repo string) {
		ctxDir := filepath.Join(filepath.Dir(repo), "ws", "context")
		guide, specs = filepath.Join(ctxDir, "guide"), filepath.Join(ctxDir, "specs")
		for path, body := range map[string]string{
			filepath.Join(guide, "a.md"):        "12345",
			filepath.Join(guide, "sub", "b.md"): "678",
			filepath.Join(specs, "spec.md"):     "1234567890",
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cfg := filepath.Join(repo, ".kluzo", "kluzo.yaml")
		raw, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		items := "\ncontext:\n  - { name: guide, repo: \"https://example.com/guide.git\", commit: \"0123456789abcdef0123456789abcdef01234567\", note: \"house style\" }\n" +
			"  - { name: specs, path: \"docs/specs\" }\n  - { name: gone, path: \"docs/gone\", note: \"never frozen\" }\n"
		if err := os.WriteFile(cfg, append(raw, items...), 0o644); err != nil {
			t.Fatal(err)
		}
	}}, impl(implemented()), rev(reviewed(true, nil)))
	e.drain()
	calls := e.runtime.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d calls", len(calls))
	}
	want := []string{guide, specs}
	for _, c := range calls {
		if !slices.Equal(c.dirs, want) {
			t.Errorf("%s got directories %v, want %v", c.role, c.dirs, want)
		}
		if f := "external context, read-only copies → " + guide + " (house style), " + specs; !strings.Contains(c.prompt, f) || strings.Contains(c.prompt, "never frozen") {
			t.Errorf("the Focus of %s lacks %q:\n%s", c.role, f, c.prompt)
		}
	}
	for _, ev := range e.events(contracts.EventSessionStarted) {
		var p contracts.SessionStarted
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatal(err)
		}
		var m prompt.Manifest
		if err := json.Unmarshal(p.Manifest, &m); err != nil {
			t.Fatal(err)
		}
		if w := []prompt.ContextSize{{Name: "guide", Bytes: 8}, {Name: "specs", Bytes: 10}}; !slices.Equal(m.Context, w) {
			t.Errorf("manifest context = %+v, want %+v", m.Context, w)
		}
	}
}
