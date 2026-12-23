package supervisor_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
)

// labelEnv is an environment whose node is blocked for a proposal (a deleted
// test file) and whose operators are kenny.
func labelEnv(t *testing.T, log *slog.Logger, approve bool) (*env, string) {
	t.Helper()
	test := "package agenda\n\nimport \"testing\"\n\nfunc TestList(t *testing.T) {}\n"
	prepare := func(repo string) {
		onMilestone(t, repo, map[string]string{"agenda_test.go": test})
		cfg := filepath.Join(repo, ".kluzo", "kluzo.yaml")
		raw, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg, []byte(strings.Replace(string(raw), "operators: []", "operators: [kenny]", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	deletes := step{role: core.RoleImplementer, files: work, remove: []string{"agenda_test.go"}, results: []any{implemented()}}
	steps := []step{deletes, rev(reviewed(true, nil, bug)),
		{role: core.RoleImplementer, files: map[string]string{"agenda.go": "package agenda\n\n// fixed\n"}, results: []any{implemented(response("F1", "fixed"))}},
		rev(reviewed(true, []map[string]any{previous("F1", "resolved")}))}
	if !approve {
		steps = []step{deletes,
			{role: core.RoleImplementer, files: map[string]string{"agenda_test.go": test}, results: []any{implemented(response("F1", "fixed"))}},
			rev(reviewed(true, nil))}
	}
	e := newEnvWith(t, envOpts{prepare: prepare, log: log}, steps...)
	e.drain()
	ps, err := e.db.Proposals(context.Background())
	if err != nil || len(ps) != 1 || ps[0].State != contracts.ProposalPending {
		t.Fatalf("proposals %+v, %v", ps, err)
	}
	return e, ps[0].ID
}

func (e *env) proposalState() (state, by string) {
	e.t.Helper()
	ps, err := e.db.Proposals(context.Background())
	if err != nil || len(ps) != 1 {
		e.t.Fatalf("proposals %+v, %v", ps, err)
	}
	return ps[0].State, ps[0].DecidedBy
}

// AC1, AC4: a new proposal is announced once on the issue of its node, with
// its id, kind, reason and how to decide it.
func TestProposalIsCommentedOnTheIssueOnce(t *testing.T) {
	e, id := labelEnv(t, nil, true)
	e.drain()
	var posted []string
	for _, c := range e.comments() {
		if strings.Contains(c, "proposal `"+id+"`") {
			posted = append(posted, c)
		}
	}
	if len(posted) != 1 {
		t.Fatalf("%d proposal comments, want 1: %q", len(posted), e.comments())
	}
	for _, want := range []string{"kind `change`", "agenda_test.go is a test file", core.ProposalLabel(id, true), core.ProposalLabel(id, false), "kluzo proposal approve " + id} {
		if !strings.Contains(posted[0], want) {
			t.Errorf("comment lacks %q:\n%s", want, posted[0])
		}
	}
}

// AC2, AC4: the approve label of an operator approves the proposal at the
// next cycle and the decision records who applied it; reject rejects.
func TestProposalLabelOfAnOperatorDecides(t *testing.T) {
	for _, approve := range []bool{true, false} {
		e, id := labelEnv(t, nil, approve)
		e.drain() // the first read positions the cursor at the present
		if err := e.tracker.LabelAs(e.issue, core.ProposalLabel(id, approve), "kenny"); err != nil {
			t.Fatal(err)
		}
		e.drain()
		want := contracts.ProposalRejected
		if approve {
			want = contracts.ProposalApproved
		}
		if state, by := e.proposalState(); state != want || by != "kenny" {
			t.Errorf("approve=%v: proposal %s by %q, want %s by kenny", approve, state, by, want)
		}
	}
}

// AC3, AC4: a label of someone who is not an operator is ignored and logged.
func TestProposalLabelOfAStrangerIsIgnored(t *testing.T) {
	var logs strings.Builder
	e, id := labelEnv(t, slog.New(slog.NewTextHandler(&logs, nil)), true)
	e.drain()
	if err := e.tracker.LabelAs(e.issue, core.ProposalLabel(id, true), "mallory"); err != nil {
		t.Fatal(err)
	}
	e.drain()
	if state, _ := e.proposalState(); state != contracts.ProposalPending {
		t.Errorf("proposal %s, want pending", state)
	}
	if !strings.Contains(logs.String(), "decision label ignored") || !strings.Contains(logs.String(), "mallory") {
		t.Errorf("the refusal was not logged: %q", logs.String())
	}
}
