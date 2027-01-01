package supervisor_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/gates"
	"github.com/kennyjsa/kluzo/internal/guard"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// onMilestone commits files on the milestone branch, as a merge of another
// node would.
func onMilestone(t *testing.T, repo string, files map[string]string) {
	t.Helper()
	run := testGit(t)
	run(repo, "checkout", "-q", "milestone/v1")
	for name, content := range files {
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(repo, "add", "-A")
	run(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "milestone change")
	run(repo, "checkout", "-q", "main")
}

// withGates rewrites the gates of kluzo.yaml.
func withGates(t *testing.T, repo, gatesYAML string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repo, ".kluzo", "kluzo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	start, end := strings.Index(s, "gates:\n"), strings.Index(s, "milestone_gates:")
	return s[:start] + gatesYAML + "\n" + s[end:]
}

// withGuardTestsOff adds guard.tests: off to kluzo.yaml.
func withGuardTestsOff(t *testing.T, repo string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repo, ".kluzo", "kluzo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(raw), "gates:\n", "guard:\n  tests: off\n\ngates:\n", 1)
}

// recording wraps the real gates and calls before ahead of each run.
type recording struct {
	ports.Gates
	mu     sync.Mutex
	runs   []ports.GateRun
	before func(ports.GateRun)
}

func (r *recording) Run(ctx context.Context, run ports.GateRun) (ports.GateResult, error) {
	r.mu.Lock()
	r.runs = append(r.runs, run)
	before := r.before
	r.mu.Unlock()
	if before != nil {
		before(run)
	}
	return r.Gates.Run(ctx, run)
}

// The gates run their commands from kluzo.yaml at the milestone tip of the
// dispatch, frozen even when the milestone changes later, with only the
// environment they allow, and the logs in logs/gates.
func TestGatesAreRealAndFrozen(t *testing.T) {
	t.Setenv("DB_URL_TEST", "db")
	t.Setenv("LEAK_X", "secret")
	var rec *recording
	frozenOnce := sync.Once{}
	e := newEnvWith(t, envOpts{
		prepare: func(repo string) {
			onMilestone(t, repo, map[string]string{".gitignore": "*.flag\n", ".kluzo/kluzo.yaml": withGates(t, repo, `gates:
  - name: build
    run: test -f agenda.go && test ! -e gate.flag
    fast: true
  - name: test
    run: test "$DB_URL_TEST" = db && test -z "$LEAK_X" && echo "$COMPOSE_PROJECT_NAME" | grep -q '^kluzo-' && test -n "$KLUZO_BASE_SHA" && test "$(git rev-parse "$KLUZO_BASE_SHA^{commit}")" = "$KLUZO_BASE_SHA"
    env_allow: [DB_URL_TEST]`)})
		},
		gates: func(repo, dir string) ports.Gates {
			rec = &recording{Gates: gates.New(gates.Config{LogDir: filepath.Join(dir, "ws", "logs", "gates")})}
			// Once the node runs, the milestone changes its gates: the node
			// keeps the ones of its dispatch.
			rec.before = func(ports.GateRun) {
				frozenOnce.Do(func() {
					onMilestone(t, repo, map[string]string{".kluzo/kluzo.yaml": withGates(t, repo, "gates:\n  - name: build\n    run: exit 1\n    fast: true\n  - name: test\n    run: exit 1")})
				})
			}
			return rec
		},
	}, step{role: core.RoleImplementer, results: []any{implemented()},
		// An ignored file the agent leaves in its worktree never reaches the
		// checkout the gates run in.
		files: map[string]string{"agenda.go": "package agenda\n", "gate.flag": "x"}}, rev(reviewed(true, nil)))
	e.drain()
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
		t.Fatalf("node = %s, moves %v", n.State, e.moves())
	}
	if rec.runs[0].Workdir == filepath.Join(e.dir, "ws", "worktrees", e.issue) {
		t.Errorf("the gates ran in the worktree of the node")
	}
	if len(rec.runs) != 3 || rec.runs[1].Command == "exit 1" || slices.Contains(rec.runs[1].Env, "LEAK_X=secret") || !slices.Contains(rec.runs[1].Env, "DB_URL_TEST=db") {
		t.Errorf("runs = %+v", rec.runs)
	}
	// The milestone moved after the review: the freshness gate runs the full
	// gates again on the rebased branch, still with the frozen definitions.
	if n, _ := e.nodeRow(); len(rec.runs) == 3 && (rec.runs[2].Gate != "test" || rec.runs[2].SHA == rec.runs[1].SHA || rec.runs[2].Command == "exit 1" || n.MergedSHA == "") {
		t.Errorf("freshness run = %+v", rec.runs[2])
	}
	for _, ev := range e.events(contracts.EventGateFinished) {
		var g contracts.GateRun
		_ = json.Unmarshal(ev.Payload, &g)
		if g.State != ports.GatePassed || !strings.Contains(g.LogRef, filepath.Join("ws", "logs", "gates")) {
			t.Errorf("gate.finished = %+v", g)
		}
		if _, err := os.Stat(g.LogRef); err != nil {
			t.Errorf("log of %s: %v", g.Gate, err)
		}
	}
}

// A red gate goes back to the implementer with its structured failures,
// from go test -json.
func TestGateFailureReachesThePromptStructured(t *testing.T) {
	failing := `{"Action":"output","Package":"ex/agenda","Test":"TestOverlap","Output":"    conflict_test.go:41: got nil, want ErrConflict\n"}
{"Action":"fail","Package":"ex/agenda","Test":"TestOverlap"}
`
	e := newEnvWith(t, envOpts{
		prepare: func(repo string) {
			onMilestone(t, repo, map[string]string{"fail.json": failing, ".kluzo/kluzo.yaml": withGates(t, repo, `gates:
  - name: build
    run: "true"
    fast: true
  - name: test
    run: test -f fixed.txt || { cat fail.json; exit 1; }`)})
		},
		gates: func(_, dir string) ports.Gates {
			return gates.New(gates.Config{LogDir: filepath.Join(dir, "ws", "logs", "gates")})
		},
	}, impl(implemented()), rev(reviewed(true, nil)),
		step{role: core.RoleImplementer, files: map[string]string{"agenda.go": "package agenda\n", "fixed.txt": "x"}, results: []any{implemented()}},
		rev(reviewed(true, nil)))
	e.drain()
	calls := e.runtime.Calls()
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated || n.Attempt != 2 || len(calls) != 4 {
		t.Fatalf("node %+v, %d calls", n, len(calls))
	}
	for _, want := range []string{"Gate `test`", "exit code 1", "- TestOverlap (conflict_test.go:41): got nil, want ErrConflict"} {
		if !strings.Contains(calls[2].prompt, want) {
			t.Errorf("the prompt of attempt 2 misses %q:\n%s", want, calls[2].prompt)
		}
	}
}

// Each guarantee of the check after the round (ADR 0020, item 2), through
// the supervisor, with a real repository.
func TestGuaranteesAfterTheRound(t *testing.T) {
	test := "package agenda\n\nimport \"testing\"\n\nfunc TestList(t *testing.T) {}\n"
	prepare := func(repo string) { onMilestone(t, repo, map[string]string{"agenda_test.go": test}) }
	withFiles := func(files map[string]string, remove ...string) step {
		return step{role: core.RoleImplementer, files: files, remove: remove, results: []any{implemented()}}
	}
	for _, tt := range []struct {
		name  string
		steps []step
		check func(t *testing.T, e *env)
	}{
		{"a protected path becomes a proposal", []step{withFiles(map[string]string{"agenda.go": "package agenda\n", ".kluzo/kluzo.yaml": "version: 1\n"})}, proposal(".kluzo/kluzo.yaml is a protected path")},
		{"a deleted test becomes a proposal", []step{withFiles(work, "agenda_test.go")}, proposal("agenda_test.go is a test file and was deleted")},
		{"a disabled test becomes a proposal", []step{withFiles(map[string]string{"agenda.go": "package agenda\n",
			"agenda_test.go": strings.Replace(test, "{}", "{\n\tt.Skip(\"later\")\n}", 1)})}, proposal("a test was disabled with t.Skip(")},
		{"the proposal of a disabled test names the rule and the line", []step{withFiles(map[string]string{"agenda.go": "package agenda\n",
			"agenda_test.go": strings.Replace(test, "{}", "{\n\tt.Skip(\"later\")\n}", 1)})}, func(t *testing.T, e *env) {
			ps, err := e.db.Proposals(context.Background())
			if err != nil || len(ps) != 1 {
				t.Fatalf("proposals %+v, %v", ps, err)
			}
			var body core.ChangeProposal
			if err := json.Unmarshal(ps[0].Payload, &body); err != nil || len(body.Changes) != 1 {
				t.Fatalf("payload %s, %v", ps[0].Payload, err)
			}
			if c := body.Changes[0]; c.Rule != guard.RuleTestDisabled || c.Line != 6 || c.Path != "agenda_test.go" {
				t.Errorf("change = %+v, want rule %s at agenda_test.go:6", c, guard.RuleTestDisabled)
			}
		}},
		{"a build constraint added to an existing test file becomes a proposal", []step{withFiles(map[string]string{"agenda.go": "package agenda\n",
			"agenda_test.go": "//go:build ignore\n\n" + test})}, proposal("a test was disabled with //go:build")},
		{"a build constraint in a new test file is no proposal", []step{
			withFiles(map[string]string{"agenda.go": "package agenda\n", "store_test.go": "//go:build integration\n\npackage agenda\n"}),
			rev(reviewed(true, nil)),
		}, func(t *testing.T, e *env) {
			if n, _ := e.nodeRow(); n.State != core.NodeIntegrated || len(e.events(contracts.EventProposalCreated)) != 0 {
				t.Errorf("node %s, moves %v", n.State, e.moves())
			}
		}},
		{"a new suppression is an automatic blocking finding, fixed in the next round", []step{
			withFiles(map[string]string{"agenda.go": "package agenda\n\nvar x = 1 //nolint:unused\n"}),
			rev(reviewed(true, nil)),
			{role: core.RoleImplementer, files: map[string]string{"agenda.go": "package agenda\n"}, results: []any{implemented(response("F1", "fixed"))}},
			// F1 is resolved by the check before this review: nothing to judge.
			rev(reviewed(true, []map[string]any{})),
		}, func(t *testing.T, e *env) {
			n, r := e.nodeRow()
			if n.State != core.NodeIntegrated || len(r.Findings.List) != 1 || !r.Findings.List[0].Auto || r.Findings.List[0].Status != core.FindingResolved {
				t.Errorf("node %s, findings %+v", n.State, r.Findings.List)
			}
			calls := e.runtime.Calls()
			if len(calls) != 4 || !strings.Contains(calls[2].prompt, "new lint suppression") {
				t.Errorf("the implementer was not sent back for the suppression: %d calls", len(calls))
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, envOpts{prepare: prepare}, tt.steps...)
			e.drain()
			tt.check(t, e)
		})
	}
}

// guard.tests: off is read from the frozen base, like protected_paths: with it
// there, a deleted, moved and renamed test pass without a proposal or a
// guard.test_replaced event; written only in the worktree of the node, it does
// not count (ADR 0031).
func TestGuardTestsOffReadsTheFrozenBase(t *testing.T) {
	old := "package agenda\n\nimport \"testing\"\n\nfunc TestList(t *testing.T) {}\n"
	tests := map[string]string{"agenda_test.go": old, "other_test.go": "package agenda\n\nfunc TestMoved(t *testing.T) {}\n", "gone_test.go": "package agenda\n"}
	t.Run("off in the base", func(t *testing.T) {
		prepare := func(repo string) {
			files := map[string]string{".kluzo/kluzo.yaml": withGuardTestsOff(t, repo)}
			maps.Copy(files, tests)
			onMilestone(t, repo, files)
		}
		e := newEnvWith(t, envOpts{prepare: prepare},
			step{role: core.RoleImplementer, remove: []string{"gone_test.go", "other_test.go"}, files: map[string]string{"agenda.go": "package agenda\n", "moved_test.go": "package agenda\n\nfunc TestMoved(t *testing.T) {}\n", "agenda_test.go": strings.Replace(old, "TestList", "TestListAll", 1)}, results: []any{implemented()}},
			rev(reviewed(true, nil)))
		e.drain()
		if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
			t.Fatalf("node %s/%s", n.State, n.BlockedReason)
		}
		if got := len(e.events(contracts.EventTestReplaced)); got != 0 {
			t.Errorf("guard.test_replaced events = %d", got)
		}
	})
	t.Run("off only in the worktree", func(t *testing.T) {
		prepare := func(repo string) { onMilestone(t, repo, tests) }
		e := newEnvWith(t, envOpts{prepare: prepare},
			step{role: core.RoleImplementer, remove: []string{"gone_test.go"}, files: map[string]string{"agenda.go": "package agenda\n", ".kluzo/kluzo.yaml": "version: 1\nguard:\n  tests: off\n"}, results: []any{implemented()}})
		e.drain()
		proposal("gone_test.go is a test file and was deleted")(t, e)
	})
}

// A test renamed or rewritten in a kept file does not stop the node: the
// round is journaled as guard.test_replaced (ADR 0027), with the lines redacted
// and cut, and the node keeps the list until a round undoes the swap.
func TestTestReplacedIsJournaled(t *testing.T) {
	old := "package agenda\n\nimport \"testing\"\n\nfunc TestList(t *testing.T) {}\n\nfunc TestOther(t *testing.T) {}\n"
	prepare := func(repo string) {
		onMilestone(t, repo, map[string]string{"agenda_test.go": old, "other_test.go": "package agenda\n\nfunc TestMoved(t *testing.T) {}\n"})
	}
	renamed := strings.Replace(old, "TestList", "TestListAll", 1)
	secret := "ghp_" + strings.Repeat("a", 30)
	long := "func TestRewritten" + strings.Repeat("x", 400) + "(t *testing.T) { _ = \"" + secret + "\" }"
	impl := func(files map[string]string, remove ...string) step {
		return step{role: core.RoleImplementer, files: files, remove: remove, results: []any{implemented()}}
	}
	t.Run("renamed, moved and rewritten", func(t *testing.T) {
		e := newEnvWith(t, envOpts{prepare: prepare},
			impl(map[string]string{"agenda.go": "package agenda\n", "agenda_test.go": strings.Replace(renamed, "func TestOther(t *testing.T) {}", long, 1),
				"other_test.go": "package agenda\n", "moved_test.go": "package agenda\n\nfunc TestMoved(t *testing.T) {}\n"}),
			rev(reviewed(true, nil)))
		e.drain()
		n, r := e.nodeRow()
		if n.State != core.NodeIntegrated {
			t.Fatalf("node %s/%s, moves %v", n.State, n.BlockedReason, e.moves())
		}
		evs := e.events(contracts.EventTestReplaced)
		if len(evs) != 1 {
			t.Fatalf("guard.test_replaced events = %d", len(evs))
		}
		var got contracts.TestReplaced
		if err := json.Unmarshal(evs[0].Payload, &got); err != nil {
			t.Fatal(err)
		}
		if got.Attempt != n.Attempt || got.Round != 1 || len(got.Files) != 1 || got.Files[0].Path != "agenda_test.go" || got.Files[0].Form != "go-test" {
			t.Fatalf("payload = %+v", got)
		}
		f := got.Files[0]
		if len(f.Removed) != 2 || len(f.Added) != 2 || f.Added[0] != "func TestListAll(t *testing.T) {}" {
			t.Errorf("lines = %q -> %q", f.Removed, f.Added)
		}
		if l := f.Added[1]; len([]rune(l)) != 300 || strings.Contains(l, secret) {
			t.Errorf("long line not cut to 300 runes: %d", len([]rune(l)))
		}
		if len(got.Moved) != 1 || got.Moved[0] != (contracts.MovedTest{From: "other_test.go", To: "moved_test.go", Decl: "func TestMoved(t *testing.T) {}"}) {
			t.Errorf("moved = %+v", got.Moved)
		}
		if len(r.Replaced) != 1 || r.Replaced[0].Path != "agenda_test.go" {
			t.Errorf("run.Replaced = %+v", r.Replaced)
		}
	})
	t.Run("a secret in a line is masked", func(t *testing.T) {
		e := newEnvWith(t, envOpts{prepare: prepare},
			impl(map[string]string{"agenda.go": "package agenda\n", "agenda_test.go": strings.Replace(old, "func TestList(t *testing.T) {}", "func TestList2(t *testing.T) { _ = \""+secret+"\" }", 1)}),
			rev(reviewed(true, nil)))
		e.drain()
		evs := e.events(contracts.EventTestReplaced)
		if len(evs) != 1 || strings.Contains(string(evs[0].Payload), secret) || !strings.Contains(string(evs[0].Payload), "[REDACTED]") {
			t.Errorf("events = %d, payload %s", len(evs), evs[0].Payload)
		}
	})
	t.Run("a replacement with a removal is a proposal and is journaled", func(t *testing.T) {
		e := newEnvWith(t, envOpts{prepare: prepare},
			impl(map[string]string{"agenda.go": "package agenda\n", "agenda_test.go": renamed}, "other_test.go"))
		e.drain()
		proposal("other_test.go is a test file and was deleted")(t, e)
		if len(e.events(contracts.EventTestReplaced)) != 1 {
			t.Errorf("guard.test_replaced events = %d", len(e.events(contracts.EventTestReplaced)))
		}
	})
	t.Run("a later round that undoes the swap leaves the list empty", func(t *testing.T) {
		e := newEnvWith(t, envOpts{prepare: prepare},
			impl(map[string]string{"agenda.go": "package agenda\n", "agenda_test.go": renamed}),
			rev(reviewed(true, nil, bug)),
			step{role: core.RoleImplementer, files: map[string]string{"agenda_test.go": old}, results: []any{implemented(response("F1", "fixed"))}},
			rev(reviewed(true, []map[string]any{previous("F1", "resolved")})))
		e.drain()
		n, r := e.nodeRow()
		if n.State != core.NodeIntegrated || len(r.Replaced) != 0 || len(e.events(contracts.EventTestReplaced)) != 1 {
			t.Errorf("node %s, replaced %+v, events %d, moves %v", n.State, r.Replaced, len(e.events(contracts.EventTestReplaced)), e.moves())
		}
	})
}

// proposal checks a node blocked for a proposal, with proposal.created and the
// reason in the comment.
func proposal(reason string) func(t *testing.T, e *env) {
	return func(t *testing.T, e *env) {
		t.Helper()
		n, _ := e.nodeRow()
		if n.State != core.NodeBlocked || n.BlockedReason != core.BlockedProposal {
			t.Fatalf("node %s/%s, moves %v", n.State, n.BlockedReason, e.moves())
		}
		if len(e.events(contracts.EventProposalCreated)) != 1 || len(e.gates.Runs()) != 0 {
			t.Errorf("proposals %d, gates %d", len(e.events(contracts.EventProposalCreated)), len(e.gates.Runs()))
		}
		if c := e.comments(); !strings.Contains(c[len(c)-1], reason) {
			t.Errorf("last comment %q misses %q", c[len(c)-1], reason)
		}
	}
}

// Credentials of the host stop every session: the workspace pauses until
// they are gone or security.allow_host_credentials is set.
func TestHostCredentialsRefuseSessions(t *testing.T) {
	host := func(context.Context) ([]string, error) {
		return []string{"gh is authenticated (/home/u/.config/gh/hosts.yml)"}, nil
	}
	e := newEnvWith(t, envOpts{host: host}, impl(implemented()))
	e.drain()
	n, _ := e.nodeRow()
	snap, _ := e.db.Snapshot(context.Background())
	if n.State != core.NodeBlocked || n.BlockedReason != core.BlockedPaused || snap.Workspace.State != core.WorkspacePaused || len(e.runtime.Calls()) != 0 {
		t.Errorf("node %s/%s, workspace %s, %d sessions", n.State, n.BlockedReason, snap.Workspace.State, len(e.runtime.Calls()))
	}
	if c := e.comments(); !strings.Contains(c[len(c)-1], "gh is authenticated") {
		t.Errorf("last comment = %q", c[len(c)-1])
	}

	allow := func(repo string) {
		path := filepath.Join(repo, ".kluzo", "kluzo.yaml")
		raw, _ := os.ReadFile(path)
		if err := os.WriteFile(path, []byte(strings.Replace(string(raw), "allow_host_credentials: false", "allow_host_credentials: true", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e = newEnvWith(t, envOpts{host: host, prepare: allow}, impl(implemented()), rev(reviewed(true, nil)))
	e.drain()
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
		t.Errorf("with allow_host_credentials: node %s", n.State)
	}
}

// A check before the session that fails (the CLI of the harness does not
// run, the host cannot be read) pauses the workspace at once, with a
// notification, outside the retries of the outbox (state-machine.md, Q71).
func TestHostCheckFailurePausesTheWorkspace(t *testing.T) {
	checks := 0
	host := func(context.Context) ([]string, error) {
		checks++
		return nil, errors.New("claude auth status: exec: \"claude\": executable file not found in $PATH")
	}
	e := newEnvWith(t, envOpts{host: host}, impl(implemented()))
	e.drain()
	n, _ := e.nodeRow()
	snap, _ := e.db.Snapshot(context.Background())
	if n.State != core.NodeBlocked || n.BlockedReason != core.BlockedPaused || snap.Workspace.State != core.WorkspacePaused || len(e.runtime.Calls()) != 0 {
		t.Errorf("node %s/%s, workspace %s, %d sessions", n.State, n.BlockedReason, snap.Workspace.State, len(e.runtime.Calls()))
	}
	if checks != 1 {
		t.Errorf("the check ran %d times: it must not go through the retries of the outbox", checks)
	}
	if failed, _ := e.db.FailedEffects(context.Background()); len(failed) != 0 {
		t.Errorf("failed effects: %+v", failed)
	}
	if sent := e.notifier.Sent(); len(sent) != 1 {
		t.Errorf("notifications = %+v", sent)
	}
	if c := e.comments(); !strings.Contains(c[len(c)-1], "host_check") || !strings.Contains(c[len(c)-1], "executable file not found") {
		t.Errorf("last comment = %q", c[len(c)-1])
	}
}

// The decision of a person on a proposal (ADR 0020, v0.1 item 10b). An
// approval lets the work go on, and the approved change, by path and
// content, does not block the next round again; a rejection sends the node
// back to the implementer with an automatic finding asking to revert it.
func TestProposalDecisions(t *testing.T) {
	test := "package agenda\n\nimport \"testing\"\n\nfunc TestList(t *testing.T) {}\n"
	prepare := func(repo string) { onMilestone(t, repo, map[string]string{"agenda_test.go": test}) }
	deletes := step{role: core.RoleImplementer, files: work, remove: []string{"agenda_test.go"}, results: []any{implemented()}}
	decide := func(t *testing.T, e *env, approved bool) {
		t.Helper()
		e.drain()
		proposal("agenda_test.go is a test file and was deleted")(t, e)
		ps, err := e.db.Proposals(context.Background())
		if err != nil || len(ps) != 1 || ps[0].State != contracts.ProposalPending || ps[0].Node != e.node || !strings.Contains(string(ps[0].Payload), `"path":"agenda_test.go"`) {
			t.Fatalf("proposals %+v, %v", ps, err)
		}
		project, err := config.Load(filepath.Join(e.repo, ".kluzo"))
		if err != nil {
			t.Fatal(err)
		}
		if err := supervisor.DecideProposal(context.Background(), e.db, ids.NewGenerator(rand.Reader), e.clock, project, ps[0].ID, approved, "kenny"); err != nil {
			t.Fatal(err)
		}
		if err := supervisor.DecideProposal(context.Background(), e.db, ids.NewGenerator(rand.Reader), e.clock, project, ps[0].ID, approved, "kenny"); !errors.Is(err, core.ErrInvalidTransition) {
			t.Errorf("decided twice: %v", err)
		}
		e.drain()
	}

	t.Run("approved", func(t *testing.T) {
		e := newEnvWith(t, envOpts{prepare: prepare}, deletes, rev(reviewed(true, nil, bug)),
			step{role: core.RoleImplementer, files: map[string]string{"agenda.go": "package agenda\n\n// fixed\n"}, results: []any{implemented(response("F1", "fixed"))}},
			rev(reviewed(true, []map[string]any{previous("F1", "resolved")})))
		decide(t, e, true)
		if n, _ := e.nodeRow(); n.State != core.NodeIntegrated || len(e.events(contracts.EventProposalCreated)) != 1 || len(e.events(contracts.EventProposalDecided)) != 1 {
			t.Errorf("node %s, proposals %d; moves %v", n.State, len(e.events(contracts.EventProposalCreated)), e.moves())
		}
	})
	t.Run("rejected", func(t *testing.T) {
		e := newEnvWith(t, envOpts{prepare: prepare}, deletes,
			step{role: core.RoleImplementer, files: map[string]string{"agenda_test.go": test}, results: []any{implemented(response("F1", "fixed"))}},
			rev(reviewed(true, nil)))
		decide(t, e, false)
		n, r := e.nodeRow()
		if n.State != core.NodeIntegrated || n.Attempt != 1 || len(r.Findings.List) != 1 || !r.Findings.List[0].Auto || r.Findings.List[0].Status != core.FindingResolved {
			t.Errorf("node %s attempt %d, findings %+v; moves %v", n.State, n.Attempt, r.Findings.List, e.moves())
		}
		if calls := e.runtime.Calls(); len(calls) != 3 || !strings.Contains(calls[1].prompt, "revert this change") {
			t.Errorf("the implementer was not sent back to revert: %d calls", len(calls))
		}
	})
}

// A node blocked on a proposal holds neither the slot nor its areas (ADR 0028,
// D5). With max_parallel 1 the loop dispatches a node in the same area as the
// blocked one, and the proposal is approved while that node is in work.
func TestBlockedNodeFreesTheSlotAndItsAreas(t *testing.T) {
	ctx := context.Background()
	test := "package agenda\n\nimport \"testing\"\n\nfunc TestList(t *testing.T) {}\n"
	prepare := func(repo string) { onMilestone(t, repo, map[string]string{"agenda_test.go": test}) }
	e := newEnvWith(t, envOpts{prepare: prepare},
		step{role: core.RoleImplementer, files: work, remove: []string{"agenda_test.go"}, results: []any{implemented()}},
		// The node in the area "ui" runs while the first one is blocked.
		impl(implemented()), rev(reviewed(true, nil)))
	// The other nodes, whichever order they run in, do their work.
	e.runtime.byRole = map[string]step{core.RoleImplementer: impl(implemented()), core.RoleReviewer: rev(reviewed(true, nil))}
	e.drain()
	proposal("agenda_test.go is a test file and was deleted")(t, e)

	gen := ids.NewGenerator(rand.Reader)
	state := e.nodeState
	same := e.addNode("Agenda UI", "agenda")
	other := e.addNode("Settings", "ui")

	for i := 0; state(same) == core.NodePlanned || state(same) == core.NodeReady; i++ {
		if i > 50 {
			t.Fatalf("the node in the area of the blocked one never ran; moves %v", e.moves())
		}
		if _, err := e.sup.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}

	ps, err := e.db.Proposals(ctx)
	if err != nil || len(ps) != 1 {
		t.Fatalf("proposals %+v, %v", ps, err)
	}
	project, err := config.Load(filepath.Join(e.repo, ".kluzo"))
	if err != nil {
		t.Fatal(err)
	}
	if err := supervisor.DecideProposal(ctx, e.db, gen, e.clock, project, ps[0].ID, true, "kenny"); err != nil {
		t.Fatalf("approve with the other node in work: %v", err)
	}
	e.drain()
	if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
		t.Errorf("the blocked node is %s; moves %v", n.State, e.moves())
	}
	for _, id := range []string{same, other} {
		if s := state(id); s != core.NodeIntegrated {
			snap, _ := e.db.Snapshot(ctx)
			n, _ := snap.Node(id)
			t.Errorf("node %s is %s: %s %s", id, s, n.BlockedReason, n.BlockedDetail)
		}
	}
}

// The PR milestone → main has the line with the count of the _test.go files
// the milestone removed and of the Skip calls it added, with guard.tests on
// and off alike (ADR 0031): the moved test file counts as removed and the
// Skip under testing.Short() as added, only counted, not classified.
func TestPRBodyCountsTheTestChangesWithGuardTestsOnAndOff(t *testing.T) {
	moved := "package agenda\n\nfunc TestMoved(t *testing.T) {}\n"
	short := "package agenda\n\nimport \"testing\"\n\nfunc TestShort(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip(\"short\")\n\t}\n}\n"
	for _, guardOff := range []bool{false, true} {
		t.Run(fmt.Sprintf("off=%v", guardOff), func(t *testing.T) {
			prepare := func(repo string) {
				run := testGit(t)
				files := map[string]string{"other_test.go": moved}
				if guardOff {
					files[".kluzo/kluzo.yaml"] = withGuardTestsOff(t, repo)
				}
				for name, content := range files {
					if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				run(repo, "add", "-A")
				run(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "tests on main")
				run(repo, "branch", "-f", "milestone/v1", "main")
			}
			e := newEnvWith(t, envOpts{prepare: prepare},
				step{role: core.RoleImplementer, remove: []string{"other_test.go"}, files: map[string]string{"agenda.go": "package agenda\n", "moved_test.go": moved, "short_test.go": short}, results: []any{implemented()}},
				rev(reviewed(true, nil)))
			e.drain()
			if n, _ := e.nodeRow(); n.State != core.NodeIntegrated {
				t.Fatalf("node %s/%s", n.State, n.BlockedReason)
			}
			pr, err := e.scm.PR(context.Background(), "1")
			if err != nil {
				t.Fatal(err)
			}
			if want := "Test changes in the milestone: 1 _test.go files removed, 1 Skip/SkipNow/Skipf calls added.\n"; !strings.Contains(pr.Body, want) {
				t.Errorf("body:\n%s\nwant %q", pr.Body, want)
			}
		})
	}
}
