package core

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// testFlow is the default node.yaml: implement, quick (fast), review, gates, merge.
var testFlow = Flow{Steps: []FlowStep{
	{ID: "implement", Kind: StepRole, Role: RoleImplementer, Phase: NodeRunning},
	{ID: "quick", Kind: StepGate, Gates: []string{"build"}, Fast: true, MaxRetries: 2},
	{ID: "review", Kind: StepRole, Role: RoleReviewer, Phase: NodeInReview, MaxRounds: 2},
	{ID: "gates", Kind: StepGate, Gates: []string{"test"}},
	{ID: "merge", Kind: StepMergeQueue},
}}

var flowLimits = Limits{MaxAttempts: 2}

func implDone(step int) SessionDone {
	return SessionDone{Step: step, State: ports.StateFinished, Raw: json.RawMessage(`{"status":"done","responses":[]}`),
		Session: &HarnessSession{Ref: "h1"}, Head: "c1", Base: "b0"}
}

func review(step int, met bool, findings ...map[string]any) SessionDone {
	raw, _ := json.Marshal(map[string]any{"criteria": []map[string]any{{"id": "AC1", "met": met}}, "findings": findings, "previous": []any{}})
	return SessionDone{Step: step, State: ports.StateFinished, Raw: raw}
}

func gates(step int, states ...string) GatesDone {
	g := GatesDone{Step: step}
	for i, s := range states {
		g.Results = append(g.Results, ports.GateResult{Gate: string(rune('a' + i)), State: s})
	}
	return g
}

// gatesWith is a step of gates with a red gate that failed with summary.
func gatesWith(step int, summary string) GatesDone {
	g := gates(step, ports.GateFailed)
	g.Results[0].Summary = summary
	return g
}

var blockingFinding = map[string]any{"severity": "blocking", "category": "correctness", "file": "a.go", "line": 1, "message": "bug", "check": "c"}

// play applies the inputs in order to a ready node and returns every decision.
func play(t *testing.T, inputs ...Input) (NodeFlow, []Decision) {
	t.Helper()
	s := NodeFlow{Node: Node{State: NodeReady}}
	var ds []Decision
	for i, in := range inputs {
		d, err := Apply(s, in, testFlow, flowLimits)
		if err != nil {
			t.Fatalf("input %d (%T): %v", i, in, err)
		}
		explained(t, d)
		s, ds = d.Next, append(ds, d)
	}
	return s, ds
}

func kindsOf(d Decision) []EffectKind {
	var out []EffectKind
	for _, e := range d.Effects {
		out = append(out, e.Kind)
	}
	return out
}

func moves(ds []Decision) []NodeState {
	var out []NodeState
	for _, d := range ds {
		for _, m := range d.Moves {
			out = append(out, m.To)
		}
	}
	return out
}

func lastSession(t *testing.T, d Decision) Effect {
	t.Helper()
	for _, e := range d.Effects {
		if e.Kind == EffectSession {
			return e
		}
	}
	t.Fatalf("no session effect in %v", kindsOf(d))
	return Effect{}
}

func TestFlowApprovedInTheFirstRound(t *testing.T) {
	s, ds := play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true), gates(3, ports.GatePassed))
	if want := []NodeState{NodeRunning, NodeInReview, NodeGating, NodeQueued}; !slices.Equal(moves(ds), want) {
		t.Errorf("moves = %v, want %v", moves(ds), want)
	}
	if !s.Run.Ready || s.Run.Step != 4 || s.Node.State != NodeQueued || s.Run.Base != "b0" {
		t.Errorf("end = %+v", s)
	}
	if e := lastSession(t, ds[0]); e.Role != RoleImplementer || e.Resume || !slices.Contains(kindsOf(ds[0]), EffectLabel) || !slices.Contains(kindsOf(ds[0]), EffectComment) {
		t.Errorf("dispatch effects = %+v", ds[0].Effects)
	}
	if k := kindsOf(ds[1]); !slices.Equal(k, []EffectKind{EffectGates}) {
		t.Errorf("after the implementer: %v, want only the fast gates (no move)", k)
	}
	if e := lastSession(t, ds[2]); e.Role != RoleReviewer || e.Step != 2 {
		t.Errorf("after the fast gates: %+v", e)
	}
}

func TestFlowReturnedWithFindings(t *testing.T) {
	s, ds := play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true, blockingFinding))
	if s.Node.State != NodeRunning || s.Node.Round != 1 || s.Run.Step != 0 || !s.Run.Rejected || s.Run.RoundBase != "c1" {
		t.Fatalf("after the rejection: %+v", s)
	}
	if e := lastSession(t, ds[3]); e.Role != RoleImplementer || !e.Resume {
		t.Errorf("the implementer resumes its session: %+v", e)
	}
	if open := s.Run.Findings.Open(); len(open) != 1 || open[0].ID != "F1" {
		t.Errorf("open = %+v", open)
	}
	if c := ds[3].Effects[1].Body; !strings.Contains(c, "review requested changes (attempt 1, round 1)") {
		t.Errorf("comment = %q", c)
	}
}

func TestFlowContestedFinding(t *testing.T) {
	contest := SessionDone{Step: 0, State: ports.StateFinished, Session: &HarnessSession{Ref: "h1"}, Head: "c2",
		Raw: json.RawMessage(`{"status":"done","responses":[{"id":"F1","action":"contested","note":"not a bug"}]}`)}
	resolved := func(status string) SessionDone {
		raw, _ := json.Marshal(map[string]any{"criteria": []map[string]any{{"id": "AC1", "met": true}}, "findings": []any{},
			"previous": []map[string]any{{"id": "F1", "status": status, "note": "n"}}})
		return SessionDone{Step: 2, State: ports.StateFinished, Raw: raw, Changed: map[string][]LineRange{"a.go": {{1, 2}}}}
	}
	base := []Input{Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true, blockingFinding), contest, gates(1, ports.GatePassed)}

	s, _ := play(t, append(slices.Clone(base), resolved("resolved"))...)
	if f := s.Run.Findings.List[0]; s.Node.State != NodeGating || !f.Contested || !f.ContestAccepted {
		t.Errorf("accepted contest: node %s, finding %+v", s.Node.State, f)
	}
	s, _ = play(t, append(slices.Clone(base), resolved("open"))...)
	if f := s.Run.Findings.List[0]; s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage || f.ContestAccepted {
		t.Errorf("refused contest at the last round: node %+v, finding %+v", s.Node, f)
	}
}

func TestFlowRoundsOver(t *testing.T) {
	s, ds := play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true, blockingFinding),
		implDone(0), gates(1, ports.GatePassed), review(2, false))
	if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage {
		t.Fatalf("node = %+v", s.Node)
	}
	if k := kindsOf(ds[len(ds)-1]); !slices.Contains(k, EffectNotify) || slices.Contains(k, EffectSession) {
		t.Errorf("effects = %v", k)
	}
}

// The detail of the triage counts the unmet criteria too: rounds over with
// AC1 unmet and no finding open is not "0 open findings" (smoke-2).
func TestFlowRoundsOverWithAnUnmetCriterion(t *testing.T) {
	s, ds := play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, false),
		implDone(0), gates(1, ports.GatePassed), review(2, false))
	if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage || len(s.Run.Findings.Open()) != 0 {
		t.Fatalf("node = %+v, open %v", s.Node, s.Run.Findings.Open())
	}
	last := ds[len(ds)-1]
	want := "the review rounds are over (max 2): 1 unmet criterion (AC1) and 0 open findings"
	if got := last.Moves[0].Detail; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
	for _, e := range last.Effects {
		if (e.Kind == EffectNotify || e.Kind == EffectComment) && !strings.Contains(e.Body, want) {
			t.Errorf("%s body = %q, want the detail", e.Kind, e.Body)
		}
	}
	// With a finding still open, both are counted, the finding with where
	// and what.
	_, ds = play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true, blockingFinding),
		implDone(0), gates(1, ports.GatePassed), review(2, false))
	want = "the review rounds are over (max 2): 1 unmet criterion (AC1) and 1 open finding (F1 blocking at a.go:1: bug)"
	if got := ds[len(ds)-1].Moves[0].Detail; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
}

func TestFlowFastGateRed(t *testing.T) {
	s, ds := play(t, Dispatch{}, implDone(0), gates(1, ports.GateFailed))
	if s.Node.State != NodeRunning || s.Node.Attempt != 1 || s.Run.FastGateFailures != 1 || s.Run.Step != 0 || len(s.Run.GateFailures) != 1 {
		t.Fatalf("after a red fast gate: %+v", s)
	}
	if e := lastSession(t, ds[2]); !e.Resume || len(ds[2].Moves) != 0 {
		t.Errorf("same session, no transition: %+v, moves %v", e, ds[2].Moves)
	}
	// Findings stay pending through fast gate retries, until the review.
	s, _ = play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true, blockingFinding), implDone(0), gates(1, ports.GateFailed))
	if !s.Run.Rejected || len(s.Run.GateFailures) != 1 {
		t.Errorf("rejected round with a red fast gate: %+v", s.Run)
	}
	// max_retries 2: the third failure blocks (each one is a different failure).
	s, _ = play(t, Dispatch{}, implDone(0), gatesWith(1, "one"), implDone(0), gatesWith(1, "two"), implDone(0), gatesWith(1, "three"))
	if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage || s.Node.Round != 0 {
		t.Errorf("after max_retries: %+v", s.Node)
	}
	// A green run moves on and keeps the counter for the attempt.
	s, _ = play(t, Dispatch{}, implDone(0), gates(1, ports.GateFailed), implDone(0), gates(1, ports.GatePassed))
	if s.Node.State != NodeInReview || s.Run.FastGateFailures != 1 || s.Run.GateFailures != nil {
		t.Errorf("after a green retry: %+v", s)
	}
}

func TestFlowFullGateRedStartsANewAttempt(t *testing.T) {
	ok := []Input{Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true)}
	s, ds := play(t, append(ok, gates(3, ports.GatePassed, ports.GateFailed))...)
	if s.Node.State != NodeRunning || s.Node.Attempt != 2 || s.Run.Step != 0 || !s.Run.Fresh || s.Run.Implementer != nil {
		t.Fatalf("after a red gate: %+v", s)
	}
	if e := lastSession(t, ds[len(ds)-1]); e.Resume || e.Role != RoleImplementer {
		t.Errorf("a new attempt starts a new session: %+v", e)
	}
	// Attempts over (MaxAttempts 2): blocked for triage.
	again := append(slices.Clone(ok), gates(3, ports.GateFailed), implDone(0), gates(1, ports.GatePassed), review(2, true), gates(3, ports.GateFailed))
	s, _ = play(t, again...)
	if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage || s.Node.Attempt != 2 {
		t.Errorf("attempts over: %+v", s.Node)
	}
}

func TestFlowSessionCauses(t *testing.T) {
	for _, tt := range []struct {
		cause     ports.Cause
		reason    BlockedReason
		workspace WorkspaceTrigger
	}{
		{ports.CauseAuth, BlockedPaused, TriggerPause},
		{ports.CauseHostCredentials, BlockedPaused, TriggerPause},
		{ports.CauseHostCheck, BlockedPaused, TriggerPause},
		{ports.CauseBudget, BlockedBudget, ""},
		{ports.CauseGuard, BlockedTriage, ""}, // the causes the table retries are in triage_test.go
		{ports.CauseRefusal, BlockedTriage, ""},
	} {
		t.Run(string(tt.cause), func(t *testing.T) {
			s, ds := play(t, Dispatch{}, SessionDone{Step: 0, State: ports.StateFailed, Cause: tt.cause, Detail: "why"})
			if s.Node.State != NodeBlocked || s.Node.BlockedReason != tt.reason || ds[1].Workspace != tt.workspace {
				t.Errorf("node %+v, workspace %q", s.Node, ds[1].Workspace)
			}
			if c := ds[1].Effects[1].Body; !strings.Contains(c, "blocked: "+string(tt.reason)) || !strings.Contains(c, "\n\nimplementer session: "+string(tt.cause)+": why") {
				t.Errorf("comment = %q", c)
			}
		})
	}
}

func TestFlowEndings(t *testing.T) {
	s, _ := play(t, Dispatch{}, SessionDone{Step: 0, State: ports.StateFinished, Raw: json.RawMessage(`{}`), Tampered: true, Detail: "refs/heads/main moved"})
	if s.Node.State != NodeFailed {
		t.Errorf("tampered: %+v", s.Node)
	}
	s, ds := play(t, Dispatch{}, SessionDone{Step: 0, State: ports.StateFinished, Raw: json.RawMessage(`{"status":"failed","reason":"x","summary":"the API is missing"}`)})
	if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage {
		t.Errorf("implementer gave up: %+v", s.Node)
	}
	if got, want := ds[1].Moves[0].Detail, "the implementer gave up (status failed, reason x): the API is missing"; got != want {
		t.Errorf("gave up: detail %q, want %q", got, want)
	}
	s, ds = play(t, Dispatch{}, SessionDone{Step: 0, State: ports.StateTimeout})
	if got := ds[1].Moves[0].Detail; s.Node.BlockedReason != BlockedTriage || got != "implementer session: timed out; triage rule block" {
		t.Errorf("timeout: node %+v, detail %q", s.Node, got)
	}
	s, _ = play(t, Dispatch{}, SessionDone{Step: 0, State: ports.StateFinished}, SessionDone{Step: 0, State: ports.StateFinished})
	if s.Node.BlockedReason != BlockedTriage {
		t.Errorf("finished without a result twice: %+v", s.Node)
	}
}

func TestFlowSessionRetry(t *testing.T) {
	s, ds := play(t, Dispatch{}, SessionRetry{Step: 0})
	if len(ds[1].Moves) != 0 || len(ds[1].Effects) != 0 || s.Node.State != NodeRunning {
		t.Errorf("after a retry: %+v, %+v", s, ds[1])
	}
	// A retried implementer round does not resume the same conversation again.
	s, _ = play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true, blockingFinding), SessionRetry{Step: 0})
	if s.Run.Implementer != nil || !s.Run.Rejected {
		t.Errorf("after a retried round: %+v", s.Run)
	}
	if _, err := Apply(s, SessionRetry{Step: 2}, testFlow, flowLimits); !errors.Is(err, ErrStaleInput) {
		t.Errorf("retry of another step: %v", err)
	}
}

func TestFlowReady(t *testing.T) {
	d, err := Apply(NodeFlow{Node: Node{State: NodePlanned}}, Ready{}, testFlow, flowLimits)
	if err != nil || d.Next.Node.State != NodeReady || len(d.Effects) != 2 || d.Effects[0].Label != "orch/ready" {
		t.Errorf("ready = %+v, %v", d, err)
	}
}

func TestFlowRefusesStaleInputs(t *testing.T) {
	s, _ := play(t, Dispatch{})
	for name, in := range map[string]Input{
		"session of another step": review(2, true),
		"gates while in a role":   gates(0, ports.GatePassed),
	} {
		if _, err := Apply(s, in, testFlow, flowLimits); !errors.Is(err, ErrStaleInput) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := Apply(s, Ready{}, testFlow, flowLimits); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("ready of a running node: %v", err)
	}
}

func TestFlowValidate(t *testing.T) {
	if err := testFlow.Validate(); err != nil {
		t.Fatal(err)
	}
	mutate := func(f func([]FlowStep) []FlowStep) Flow { return Flow{Steps: f(slices.Clone(testFlow.Steps))} }
	for name, f := range map[string]Flow{
		"reviewer first":       mutate(func(s []FlowStep) []FlowStep { s[0], s[2] = s[2], s[0]; return s }),
		"merge not last":       mutate(func(s []FlowStep) []FlowStep { s[3], s[4] = s[4], s[3]; return s }),
		"no reviewer":          mutate(func(s []FlowStep) []FlowStep { return slices.Delete(s, 2, 4) }),
		"fast after review":    mutate(func(s []FlowStep) []FlowStep { s[3].Fast = true; return s }),
		"full before review":   mutate(func(s []FlowStep) []FlowStep { s[1].Fast = false; return s }),
		"no max_rounds":        mutate(func(s []FlowStep) []FlowStep { s[2].MaxRounds = 0; return s }),
		"review not in_review": mutate(func(s []FlowStep) []FlowStep { s[2].Phase = ""; return s }),
		"implementer phase":    mutate(func(s []FlowStep) []FlowStep { s[0].Phase = NodeInReview; return s }),
		"two reviewers":        mutate(func(s []FlowStep) []FlowStep { return slices.Insert(s, 3, s[2]) }),
		"fail to the review":   mutate(func(s []FlowStep) []FlowStep { s[3].OnFail = 2; return s }),
		"too short":            {Steps: testFlow.Steps[:1]},
	} {
		if err := f.Validate(); !errors.Is(err, ErrFlowShape) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestTransitionComment(t *testing.T) {
	got := TransitionComment(NodeRunning, Node{State: NodeInReview, Attempt: 1}, NodeEvent{Trigger: TriggerImplementerDone}, "ignored")
	if got != "**Kluzo** · `running` → `in_review` · implementer delivered (attempt 1, round 0)" {
		t.Errorf("comment = %q", got)
	}
	got = TransitionComment(NodeRunning, Node{State: NodeBlocked, Attempt: 2, Round: 1}, NodeEvent{Trigger: TriggerBlock, Reason: BlockedBudget}, "spent\n  all ")
	if got != "**Kluzo** · `running` → `blocked` · blocked: budget (attempt 2, round 1)\n\nspent all" {
		t.Errorf("comment = %q", got)
	}
	for trig := range nodeTriggerSet() {
		if _, ok := commentReasons[trig]; !ok && trig != TriggerBlock {
			t.Errorf("no comment words for %s", trig)
		}
	}
}

// nodeTriggerSet lists every trigger of the transition table and the "any state" rows.
func nodeTriggerSet() map[NodeTrigger]bool {
	set := map[NodeTrigger]bool{TriggerBlock: true, TriggerUnblock: true, TriggerFail: true, TriggerCancel: true}
	for _, e := range nodeTable {
		set[e.trigger] = true
	}
	return set
}

// The check after an implementer round (ADR 0020): a change that needs a
// human blocks the node as a proposal; a new suppression is an automatic
// blocking finding that only the check resolves.
func TestFlowGuaranteesAfterTheRound(t *testing.T) {
	suppression := Finding{Category: "style", File: "a.go", Line: 3, Message: "new lint suppression `//nolint`", Check: "golangci-lint run"}
	withAuto := func(step int, auto ...Finding) SessionDone {
		d := implDone(step)
		d.Auto = auto
		return d
	}
	for _, tt := range []struct {
		name   string
		inputs []Input
		check  func(t *testing.T, s NodeFlow, ds []Decision)
	}{
		{"a protected path blocks as a proposal", []Input{Dispatch{}, func() SessionDone {
			d := implDone(0)
			d.Proposal = []ProposalChange{{Path: ".kluzo/kluzo.yaml", Reason: ".kluzo/kluzo.yaml is a protected path", Hash: "h1"}, {Path: "a_test.go", Reason: "a_test.go is a test file and was deleted"}}
			return d
		}()}, func(t *testing.T, s NodeFlow, ds []Decision) {
			if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedProposal || s.Run.Step != 0 || s.Run.Head != "c1" {
				t.Errorf("node %+v, run %+v", s.Node, s.Run)
			}
			if !slices.Contains(kindsOf(ds[1]), EffectNotify) || slices.Contains(kindsOf(ds[1]), EffectGates) {
				t.Errorf("effects = %v", kindsOf(ds[1]))
			}
		}},
		{"a blocking proposal of the session blocks the node without a result", []Input{Dispatch{}, SessionDone{Step: 0, State: ports.StateFailed, Cause: ports.CauseNoResult, Proposed: true}},
			func(t *testing.T, s NodeFlow, ds []Decision) {
				if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedProposal || s.Run.Step != 0 || s.Run.Pending != nil || s.Run.Head != "" {
					t.Errorf("node %+v, run %+v", s.Node, s.Run)
				}
				if !slices.Contains(kindsOf(ds[1]), EffectNotify) || slices.Contains(kindsOf(ds[1]), EffectGates) {
					t.Errorf("effects = %v", kindsOf(ds[1]))
				}
			}},
		{"a blocking question of the implementer blocks the node and keeps the conversation", []Input{Dispatch{}, SessionDone{Step: 0, State: ports.StateFailed, Cause: ports.CauseNoResult, Asked: true, Session: &HarnessSession{Ref: "h1"}}},
			func(t *testing.T, s NodeFlow, ds []Decision) {
				if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedQuestion || s.Run.Step != 0 || s.Run.Implementer == nil || s.Run.Implementer.Ref != "h1" {
					t.Errorf("node %+v, run %+v", s.Node, s.Run)
				}
				if !slices.Contains(kindsOf(ds[1]), EffectNotify) || slices.Contains(kindsOf(ds[1]), EffectGates) || slices.Contains(kindsOf(ds[1]), EffectTriage) {
					t.Errorf("effects = %v", kindsOf(ds[1]))
				}
			}},
		{"the answer to a blocking question resumes the implementer with it", []Input{Dispatch{}, SessionDone{Step: 0, State: ports.StateFailed, Cause: ports.CauseNoResult, Asked: true, Session: &HarnessSession{Ref: "h1"}},
			QuestionAnswered{Answer: Answer{QuestionID: "qs_1", By: "kenny", Text: "yes"}}},
			func(t *testing.T, s NodeFlow, ds []Decision) {
				if s.Node.State != NodeRunning || s.Run.Step != 0 || len(s.Run.Answers) != 1 || s.Run.Answers[0].Text != "yes" {
					t.Errorf("node %+v, run %+v", s.Node, s.Run)
				}
				if e := lastSession(t, ds[2]); e.Role != RoleImplementer || !e.Resume {
					t.Errorf("session %+v", e)
				}
			}},
		{"the answers go with the next result of the implementer", []Input{Dispatch{}, SessionDone{Step: 0, State: ports.StateFailed, Cause: ports.CauseNoResult, Asked: true, Session: &HarnessSession{Ref: "h1"}},
			QuestionAnswered{Answer: Answer{QuestionID: "qs_1", By: "kenny", Text: "yes"}}, implDone(0)},
			func(t *testing.T, s NodeFlow, _ []Decision) {
				if len(s.Run.Answers) != 0 {
					t.Errorf("answers kept: %+v", s.Run.Answers)
				}
			}},
		{"a blocking question of the reviewer unblocks without an implementer answer", []Input{Dispatch{}, implDone(0), gates(1, ports.GatePassed), SessionDone{Step: 2, State: ports.StateFailed, Cause: ports.CauseNoResult, Asked: true},
			QuestionAnswered{Answer: Answer{QuestionID: "qs_1", By: "kenny", Text: "yes"}}},
			func(t *testing.T, s NodeFlow, _ []Decision) {
				if s.Node.State != NodeInReview || s.Run.Step != 2 || len(s.Run.Answers) != 0 {
					t.Errorf("node %+v, run %+v", s.Node, s.Run)
				}
			}},
		{"a blocking proposal of the reviewer blocks the node in review", []Input{Dispatch{}, implDone(0), gates(1, ports.GatePassed), SessionDone{Step: 2, State: ports.StateFailed, Cause: ports.CauseNoResult, Proposed: true}},
			func(t *testing.T, s NodeFlow, _ []Decision) {
				if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedProposal || s.Run.Step != 2 {
					t.Errorf("node %+v, run %+v", s.Node, s.Run)
				}
			}},
		{"a suppression is an automatic blocking finding", []Input{Dispatch{}, withAuto(0, suppression), gates(1, ports.GatePassed), review(2, true)},
			func(t *testing.T, s NodeFlow, _ []Decision) {
				open := s.Run.Findings.Open()
				if len(open) != 1 || !open[0].Auto || open[0].Severity != SeverityBlocking || open[0].ID != "F1" || s.Node.State != NodeRunning || !s.Run.Rejected {
					t.Errorf("findings %+v, node %+v", open, s.Node)
				}
			}},
		{"the reviewer cannot resolve it, the check does", []Input{Dispatch{}, withAuto(0, suppression), gates(1, ports.GatePassed), review(2, true),
			withAuto(0, suppression), gates(1, ports.GatePassed), reviewPrev(2, "F1")},
			func(t *testing.T, s NodeFlow, _ []Decision) {
				if open := s.Run.Findings.Open(); len(open) != 1 || s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage {
					t.Errorf("open %+v, node %+v (max_rounds 2: the rounds are over)", open, s.Node)
				}
			}},
		{"a replaced test is kept with a proposal", []Input{Dispatch{}, func() SessionDone {
			d := implDone(0)
			d.Replaced = []contracts.ReplacedFile{{Path: "a_test.go", Form: "go-test", Removed: []string{"func TestA("}, Added: []string{"func TestB("}}}
			d.Proposal = []ProposalChange{{Path: "b_test.go", Reason: "a test was removed"}}
			return d
		}()}, func(t *testing.T, s NodeFlow, _ []Decision) {
			if s.Node.BlockedReason != BlockedProposal || len(s.Run.Replaced) != 1 || s.Run.Replaced[0].Path != "a_test.go" {
				t.Errorf("node %+v, replaced %+v", s.Node, s.Run.Replaced)
			}
		}},
		{"a later round that undoes the swap clears the list", []Input{Dispatch{}, func() SessionDone {
			d := implDone(0)
			d.Replaced = []contracts.ReplacedFile{{Path: "a_test.go", Form: "go-test"}}
			return d
		}(), gates(1, ports.GatePassed), review(2, true, blockingFinding), implDone(0)}, func(t *testing.T, s NodeFlow, _ []Decision) {
			if s.Node.State != NodeRunning || len(s.Run.Replaced) != 0 {
				t.Errorf("node %+v, replaced %+v", s.Node, s.Run.Replaced)
			}
		}},
		{"a replaced test does not block the node", []Input{Dispatch{}, func() SessionDone {
			d := implDone(0)
			d.Replaced = []contracts.ReplacedFile{{Path: "a_test.go", Form: "go-test"}}
			return d
		}()}, func(t *testing.T, s NodeFlow, _ []Decision) {
			if s.Node.State != NodeRunning || len(s.Run.Replaced) != 1 {
				t.Errorf("node %+v, replaced %+v", s.Node, s.Run.Replaced)
			}
		}},
		{"fixed in the next round", []Input{Dispatch{}, withAuto(0, suppression), gates(1, ports.GatePassed), review(2, true),
			withAuto(0), gates(1, ports.GatePassed), reviewPrev(2, "F1"), gates(3, ports.GatePassed)},
			func(t *testing.T, s NodeFlow, _ []Decision) {
				if len(s.Run.Findings.Open()) != 0 || s.Run.Findings.List[0].Status != FindingResolved || s.Node.State != NodeQueued {
					t.Errorf("findings %+v, node %+v", s.Run.Findings, s.Node)
				}
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, ds := play(t, tt.inputs...)
			tt.check(t, s, ds)
		})
	}
}

// reviewPrev approves, marking the previous findings resolved.
func reviewPrev(step int, ids ...string) SessionDone {
	prev := make([]map[string]any, len(ids))
	for i, id := range ids {
		prev[i] = map[string]any{"id": id, "status": "resolved", "note": "n"}
	}
	raw, _ := json.Marshal(map[string]any{"criteria": []map[string]any{{"id": "AC1", "met": true}}, "findings": []any{}, "previous": prev})
	return SessionDone{Step: step, State: ports.StateFinished, Raw: raw}
}

func TestSyncAuto(t *testing.T) {
	a := Finding{File: "a.go", Line: 3, Message: "m1"}
	b := Finding{File: "b.go", Line: 1, Message: "m2"}
	manual := Finding{File: "a.go", Line: 3, Message: "m1", Severity: SeverityMajor}
	fs, _ := Findings{}.Add(1, 1, manual)
	fs = fs.SyncAuto(1, 1, []Finding{a, a, b})
	if len(fs.List) != 3 || fs.List[1].ID != "F2" || !fs.List[1].Auto || fs.List[0].Auto || fs.List[2].Message != "m2" {
		t.Fatalf("first sync = %+v", fs.List)
	}
	moved := a
	moved.Line = 9
	fs = fs.SyncAuto(1, 2, []Finding{moved})
	if fs.List[1].Status != FindingOpen || fs.List[1].Line != 9 || fs.List[2].Status != FindingResolved || fs.List[0].Status != FindingOpen || len(fs.List) != 3 {
		t.Errorf("second sync = %+v", fs.List)
	}
	fs = fs.SyncAuto(2, 1, []Finding{b})
	if fs.List[1].Status != FindingResolved || fs.List[2].Status != FindingOpen || len(fs.List) != 3 {
		t.Errorf("third sync (b again) = %+v", fs.List)
	}
}

// toQueue plays a node to the merge queue: approved in the first round, from
// base b0, at c1.
var toQueue = []Input{Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true), gates(3, ports.GatePassed)}

// The merge queue (ADR 0009), by table: the turn starts the rebase; a clean
// rebase on the reviewed tip merges, on a moved tip runs the full gates again
// (freshness); a conflict or red freshness gates start a new attempt with the
// cause, or block the node when the attempts are over; the merge integrates
// the node and cleans it up.
func TestFlowMergeQueue(t *testing.T) {
	conflict := &IntegrationFailure{ConflictFiles: []string{"a.go"}, Markers: "<<<<<<<"}
	for _, tt := range []struct {
		name    string
		inputs  []Input
		state   NodeState
		effects []EffectKind // of the last decision, without labels and comments
		check   func(t *testing.T, s NodeFlow, last Decision)
	}{
		{"the turn starts the rebase", []Input{QueueTurn{}}, NodeIntegrating, []EffectKind{EffectRebase}, nil},
		{"a clean rebase on the reviewed tip merges", []Input{QueueTurn{}, Rebased{Tip: "b0", Head: "c1"}}, NodeIntegrating, []EffectKind{EffectMerge},
			func(t *testing.T, _ NodeFlow, last Decision) {
				if f := last.Freshness; f == nil || f.Rerun || f.Reviewed != "b0" || f.Tip != "b0" {
					t.Errorf("freshness = %+v", f)
				}
			}},
		{"a moved tip runs the full gates again", []Input{QueueTurn{}, Rebased{Tip: "t1", Head: "c2"}}, NodeIntegrating, []EffectKind{EffectGates},
			func(t *testing.T, s NodeFlow, last Decision) {
				if f := last.Freshness; f == nil || !f.Rerun || s.Run.Head != "c2" || s.Run.Tip != "t1" || !last.Effects[0].Freshness || last.Effects[0].Step != 4 {
					t.Errorf("freshness = %+v, run %+v, effects %+v", f, s.Run, last.Effects)
				}
			}},
		{"green freshness gates merge", []Input{QueueTurn{}, Rebased{Tip: "t1", Head: "c2"}, GatesDone{Step: 4, Freshness: true, Results: []ports.GateResult{{Gate: "test", State: ports.GatePassed}}}},
			NodeIntegrating, []EffectKind{EffectMerge}, nil},
		{"red freshness gates start a new attempt", []Input{QueueTurn{}, Rebased{Tip: "t1", Head: "c2"},
			GatesDone{Step: 4, Freshness: true, Changed: "x.go", Results: []ports.GateResult{{Gate: "test", State: ports.GateFailed}}}},
			NodeRunning, []EffectKind{EffectSession},
			func(t *testing.T, s NodeFlow, _ Decision) {
				if s.Node.Attempt != 2 || !s.Run.Fresh || s.Run.Ready || s.Run.Integration == nil || s.Run.Integration.Freshness != "x.go" || len(s.Run.GateFailures) != 1 {
					t.Errorf("after red freshness gates: %+v", s)
				}
			}},
		{"a conflict starts a new attempt with the cause", []Input{QueueTurn{}, Rebased{Conflict: conflict}}, NodeRunning, []EffectKind{EffectSession},
			func(t *testing.T, s NodeFlow, _ Decision) {
				if s.Node.Attempt != 2 || s.Run.Step != 0 || !s.Run.Fresh || s.Run.Implementer != nil || s.Run.Integration != conflict {
					t.Errorf("after a conflict: %+v", s)
				}
			}},
		{"the cause clears when the implementer delivers", []Input{QueueTurn{}, Rebased{Conflict: conflict}, implDone(0)}, NodeRunning, []EffectKind{EffectGates},
			func(t *testing.T, s NodeFlow, _ Decision) {
				if s.Run.Integration != nil {
					t.Errorf("integration cause kept: %+v", s.Run.Integration)
				}
			}},
		{"a conflict on the last attempt blocks", []Input{QueueTurn{}, Rebased{Conflict: conflict}, implDone(0), gates(1, ports.GatePassed), review(2, true), gates(3, ports.GatePassed), QueueTurn{}, Rebased{Conflict: conflict}},
			NodeBlocked, []EffectKind{EffectNotify},
			func(t *testing.T, s NodeFlow, _ Decision) {
				if s.Node.BlockedReason != BlockedTriage {
					t.Errorf("blocked for %s", s.Node.BlockedReason)
				}
			}},
		{"a tip moved before the merge rebases again", []Input{QueueTurn{}, Rebased{Tip: "b0", Head: "c1"}, TipMoved{}}, NodeIntegrating, []EffectKind{EffectRebase}, nil},
		{"the merge integrates and cleans up", []Input{QueueTurn{}, Rebased{Tip: "b0", Head: "c1"}, Merged{SHA: "m1"}}, NodeIntegrated, []EffectKind{EffectCleanupNode}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, ds := play(t, append(slices.Clone(toQueue), tt.inputs...)...)
			last := ds[len(ds)-1]
			if s.Node.State != tt.state {
				t.Fatalf("state = %s, want %s (moves %v)", s.Node.State, tt.state, moves(ds))
			}
			var got []EffectKind
			for _, k := range kindsOf(last) {
				if k != EffectLabel && k != EffectComment {
					got = append(got, k)
				}
			}
			if !slices.Equal(got, tt.effects) {
				t.Errorf("effects = %v, want %v", got, tt.effects)
			}
			if tt.check != nil {
				tt.check(t, s, last)
			}
		})
	}
}

// Inputs of the merge queue for a node that is not integrating are stale, and
// a cancelled node is cleaned up like an integrated one; a failed one is not.
func TestFlowMergeQueueStaleAndEndings(t *testing.T) {
	s, _ := play(t, toQueue...)
	for name, in := range map[string]Input{
		"rebase while queued":          Rebased{Tip: "b0", Head: "c1"},
		"merge while queued":           Merged{SHA: "m"},
		"moved tip while queued":       TipMoved{},
		"freshness gates while queued": GatesDone{Step: 4, Freshness: true},
	} {
		if _, err := Apply(s, in, testFlow, flowLimits); !errors.Is(err, ErrStaleInput) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	d := &decider{d: Decision{Next: s}, flow: testFlow, lim: flowLimits}
	if err := d.move(NodeEvent{Trigger: TriggerCancel}, flowLimits, ""); err != nil || !slices.Contains(kindsOf(d.d), EffectCleanupNode) {
		t.Errorf("cancel: %v, effects %v", err, kindsOf(d.d))
	}
	d = &decider{d: Decision{Next: s}, flow: testFlow, lim: flowLimits}
	if err := d.fail("x"); err != nil || slices.Contains(kindsOf(d.d), EffectCleanupNode) {
		t.Errorf("fail: %v, effects %v", err, kindsOf(d.d))
	}
}

func TestFullGates(t *testing.T) {
	if got := testFlow.FullGates(); !slices.Equal(got, []string{"test"}) {
		t.Errorf("FullGates = %v", got)
	}
}

// proposalChanges are the changes of the proposal the node is blocked for.
var proposalChanges = []ProposalChange{{Path: ".kluzo/kluzo.yaml", Reason: ".kluzo/kluzo.yaml is a protected path", Hash: "h1"}}

// blockedForProposal plays a dispatch and an implementer round whose work needs a
// proposal.
func blockedForProposal(t *testing.T) (NodeFlow, []Decision) {
	t.Helper()
	d := implDone(0)
	d.Proposal = proposalChanges
	return play(t, Dispatch{}, d)
}

// applyTo applies one input to s.
func applyTo(t *testing.T, s NodeFlow, in Input) (Decision, error) {
	t.Helper()
	d, err := Apply(s, in, testFlow, flowLimits)
	if err == nil {
		explained(t, d)
	}
	return d, err
}

// explained checks that every move to blocked or failed says why, for a
// person.
func explained(t *testing.T, d Decision) {
	t.Helper()
	for _, m := range d.Moves {
		if (m.To == NodeBlocked || m.To == NodeFailed) && strings.TrimSpace(m.Detail) == "" {
			t.Errorf("move %s → %s without a detail", m.Event.Trigger, m.To)
		}
	}
}

// The decision of a person on the proposal (ADR 0020, v0.1 item 10b): the
// approval lets the work go on to the next step; the rejection sends the node
// back to the implementer with an automatic finding asking to revert it.
func TestFlowProposalDecided(t *testing.T) {
	s, _ := blockedForProposal(t)
	d, err := applyTo(t, s, ProposalDecided{Approved: true, By: "kenny", Changes: proposalChanges})
	if err != nil {
		t.Fatal(err)
	}
	if n := d.Next.Node; n.State != NodeRunning || n.Attempt != 1 || n.Round != 0 || d.Next.Run.Step != 1 || !slices.Contains(kindsOf(d), EffectGates) {
		t.Errorf("approved: node %+v, step %d, effects %v", n, d.Next.Run.Step, kindsOf(d))
	}
	if !strings.Contains(d.Effects[1].Body, "unblocked") {
		t.Errorf("comment = %q", d.Effects[1].Body)
	}

	d, err = applyTo(t, s, ProposalDecided{Approved: false, By: "kenny", Changes: proposalChanges})
	if err != nil {
		t.Fatal(err)
	}
	open := d.Next.Run.Findings.Open()
	if n := d.Next.Node; n.State != NodeRunning || n.Attempt != 1 || n.Round != 0 || d.Next.Run.Step != 0 || !d.Next.Run.Rejected {
		t.Errorf("rejected: node %+v, run %+v", n, d.Next.Run)
	}
	if len(open) != 1 || !open[0].Auto || open[0].File != ".kluzo/kluzo.yaml" || !strings.Contains(open[0].Message, "revert") || open[0].Severity != SeverityBlocking {
		t.Errorf("findings %+v", open)
	}
	if e := lastSession(t, d); e.Role != RoleImplementer || !e.Resume {
		t.Errorf("session %+v", e)
	}
	// The reviewer cannot resolve the finding: it is automatic.
	if _, err := applyTo(t, NodeFlow{Node: Node{State: NodeRunning, Attempt: 1}}, ProposalDecided{Approved: true}); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("a decision on a node not blocked for a proposal: %v", err)
	}
}

// The exit of a blocked node by a person (v0.1 item 10b): unblock runs the
// current step again in the state it was blocked in; retry starts a new
// attempt while attempts are left; cancel removes it, not in the middle of
// work. A proposal or a question has its own way out.
func TestFlowHumanExits(t *testing.T) {
	s, _ := play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true, blockingFinding), implDone(0), gates(1, ports.GatePassed), review(2, true, blockingFinding))
	if s.Node.State != NodeBlocked || s.Node.PrevState != NodeInReview || s.Node.BlockedReason != BlockedTriage {
		t.Fatalf("setup: %+v", s.Node)
	}
	d, err := applyTo(t, s, Unblock{By: "kenny"})
	if err != nil {
		t.Fatal(err)
	}
	if e := lastSession(t, d); d.Next.Node.State != NodeInReview || d.Next.Node.Attempt != 1 || e.Role != RoleReviewer || !strings.Contains(d.Effects[1].Body, "unblocked") {
		t.Errorf("unblock: node %+v, effects %+v", d.Next.Node, d.Effects)
	}

	d, err = applyTo(t, s, Retry{By: "kenny"})
	if err != nil {
		t.Fatal(err)
	}
	if e := lastSession(t, d); d.Next.Node.State != NodeRunning || d.Next.Node.Attempt != 2 || d.Next.Node.Round != 0 || !d.Next.Run.Fresh || d.Next.Run.Step != 0 || e.Role != RoleImplementer || e.Resume {
		t.Errorf("retry: node %+v, run %+v", d.Next.Node, d.Next.Run)
	}
	if _, err := applyTo(t, d.Next, Retry{}); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("retry of a running node: %v", err)
	}
	last := s
	last.Node.Attempt = flowLimits.MaxAttempts
	if _, err := applyTo(t, last, Retry{}); !errors.Is(err, ErrLimitReached) {
		t.Errorf("retry without attempts left: %v", err)
	}

	d, err = applyTo(t, s, Cancel{By: "kenny"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Next.Node.State != NodeCancelled || !slices.Contains(kindsOf(d), EffectCleanupNode) {
		t.Errorf("cancel: node %+v, effects %v", d.Next.Node, kindsOf(d))
	}
	running, _ := play(t, Dispatch{})
	if _, err := applyTo(t, running, Cancel{}); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("cancel in the middle of work: %v", err)
	}
	if d, err := applyTo(t, NodeFlow{Node: Node{State: NodePlanned}}, Cancel{}); err != nil || d.Next.Node.State != NodeCancelled {
		t.Errorf("cancel a planned node: %+v %v", d.Next.Node, err)
	}
	// A failed node leaves the milestone only by a cancel; its worktree,
	// kept while it was failed, goes with it (state-machine.md).
	failed := NodeFlow{Node: Node{State: NodeFailed, Attempt: 1}}
	if d, err := applyTo(t, failed, Cancel{By: "kenny"}); err != nil || d.Next.Node.State != NodeCancelled || !slices.Contains(kindsOf(d), EffectCleanupNode) {
		t.Errorf("cancel a failed node: %+v %v %v", d.Next.Node, kindsOf(d), err)
	}
	// The cancel says who, and keeps why the node had stopped.
	for _, c := range []struct {
		from NodeFlow
		want string
	}{
		{failed, "cancelled by kenny; it was failed: the session changed the repository"},
		{s, "cancelled by kenny; it was blocked (triage): the session changed the repository"},
		{NodeFlow{Node: Node{State: NodePlanned}}, "cancelled by kenny"},
	} {
		d, err := applyTo(t, c.from, Cancel{By: "kenny", Before: "the session changed the repository"})
		if err != nil || d.Moves[0].Detail != c.want {
			t.Errorf("cancel from %s: detail %q, want %q (%v)", c.from.Node.State, d.Moves[0].Detail, c.want, err)
		}
	}
	for _, in := range []Input{Unblock{}, Retry{}} {
		if _, err := applyTo(t, failed, in); !errors.Is(err, ErrInvalidTransition) {
			t.Errorf("%T of a failed node: %v", in, err)
		}
	}

	proposal, _ := blockedForProposal(t)
	question := s
	question.Node.BlockedReason = BlockedQuestion
	for _, b := range []NodeFlow{proposal, question} {
		for _, in := range []Input{Unblock{}, Retry{}} {
			if _, err := applyTo(t, b, in); !errors.Is(err, ErrInvalidTransition) {
				t.Errorf("%T of a node blocked for %s: %v", in, b.Node.BlockedReason, err)
			}
		}
	}

	// An answer takes only a node blocked for a question.
	for _, b := range []NodeFlow{proposal, s, failed} {
		if _, err := applyTo(t, b, QuestionAnswered{}); !errors.Is(err, ErrInvalidTransition) {
			t.Errorf("an answer to a node %s (%s): %v", b.Node.State, b.Node.BlockedReason, err)
		}
	}

	// Blocked while integrating: unblock rebases again.
	integrating := NodeFlow{Node: Node{State: NodeBlocked, PrevState: NodeIntegrating, BlockedReason: BlockedTriage, Attempt: 2}, Run: Run{Step: 4, Ready: true}}
	if d, err := applyTo(t, integrating, Unblock{}); err != nil || d.Next.Node.State != NodeIntegrating || !slices.Contains(kindsOf(d), EffectRebase) {
		t.Errorf("unblock while integrating: %+v %v %v", d.Next.Node, kindsOf(d), err)
	}
	// Blocked before the dispatch: unblock leaves it to the scheduler.
	planned := NodeFlow{Node: Node{State: NodeBlocked, PrevState: NodePlanned, BlockedReason: BlockedDependencyFailed}}
	if d, err := applyTo(t, planned, Unblock{}); err != nil || d.Next.Node.State != NodePlanned || slices.Contains(kindsOf(d), EffectSession) {
		t.Errorf("unblock before the dispatch: %+v %v %v", d.Next.Node, kindsOf(d), err)
	}
}

func TestFlowFailureSignatures(t *testing.T) {
	failedGate := gates(3, ports.GateFailed)
	failedGate.Results[0].Summary = "x/y.go:45:2: boom (1.2s)"
	conflict := &IntegrationFailure{ConflictFiles: []string{"a.go"}}
	tests := []struct {
		name   string
		inputs []Input
		cause  string
		stage  string
		gate   string
		text   string
	}{
		{"session", []Input{Dispatch{}, SessionDone{Step: 0, State: ports.StateFailed, Cause: ports.CauseGuard, Detail: "boom 7"}}, "guard", "implementer", "", "boom 7"},
		{"timeout", []Input{Dispatch{}, SessionDone{Step: 0, State: ports.StateTimeout, Detail: "after 30m0s"}}, "timeout", "implementer", "", "after 30m0s"},
		{"gate", []Input{Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true), failedGate}, "gate_failed", "gate", "a", "x/y.go:45:2: boom (1.2s)"},
		{"integration", []Input{Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true), gates(3, ports.GatePassed), QueueTurn{}, Rebased{Conflict: conflict}},
			"rebase_conflict", StageIntegration, "", "rebase conflict in a.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ds := play(t, tt.inputs...)
			var got *contracts.FailureSignature
			for _, d := range ds {
				for _, m := range d.Moves {
					if m.Event.Signature != nil {
						got = m.Event.Signature
					}
				}
			}
			want := NewSignature(tt.cause, tt.stage, tt.gate, tt.text)
			if got == nil || *got != *want {
				t.Fatalf("signature %+v, want %+v", got, want)
			}
		})
	}
	_, ds := play(t, Dispatch{}, implDone(0), gates(1, ports.GatePassed), review(2, true))
	for _, d := range ds {
		for _, m := range d.Moves {
			if m.Event.Signature != nil {
				t.Errorf("a move that is not a failure has a signature: %+v", m)
			}
		}
	}
}

func TestFlowSwitchModel(t *testing.T) {
	ok := []Input{Dispatch{}, SwitchModel{Role: RoleImplementer, Model: "opus"}}
	s, _ := play(t, ok...)
	if s.Node.State != NodeRunning || s.Run.ModelFor(RoleImplementer, "sonnet") != "opus" || s.Run.ModelFor(RoleReviewer, "sonnet") != "sonnet" {
		t.Fatalf("after the switch: %+v", s)
	}
	// The switch holds through the rounds of the attempt and ends with it.
	s, _ = play(t, append(ok, implDone(0), gates(1, ports.GatePassed), review(2, true))...)
	if s.Run.ModelFor(RoleImplementer, "sonnet") != "opus" {
		t.Errorf("the switch did not hold: %+v", s.Run)
	}
	s, _ = play(t, append(ok, implDone(0), gates(1, ports.GatePassed), review(2, true), gates(3, ports.GatePassed, ports.GateFailed))...)
	if s.Node.Attempt != 2 || s.Run.ModelFor(RoleImplementer, "sonnet") != "sonnet" {
		t.Errorf("a new attempt keeps the switch: %+v", s)
	}
	// No fallback model: the node blocks with the reason.
	s, ds := play(t, Dispatch{}, SwitchModel{Role: RoleImplementer})
	if s.Node.State != NodeBlocked || s.Node.BlockedReason != BlockedTriage || ds[1].Moves[0].Detail != NoFallbackDetail || s.Run.Switched != nil {
		t.Errorf("no fallback: %+v", s)
	}
}
