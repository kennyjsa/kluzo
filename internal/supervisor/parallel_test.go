package supervisor_test

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// maxParallel sets scheduler.max_parallel of the repository the supervisor
// loads.
func maxParallel(t *testing.T, repo string, n string) {
	t.Helper()
	path := filepath.Join(repo, ".kluzo", "kluzo.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "max_parallel: 1") {
		t.Fatal("kluzo.yaml has no max_parallel: 1")
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), "max_parallel: 1", "max_parallel: "+n, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// held makes every session of the roles wait for hold.
func (e *env) held(hold chan struct{}) {
	impl, rev := impl(implemented()), rev(reviewed(true, nil))
	impl.hold, rev.hold = hold, hold
	e.runtime.byRole = map[string]step{core.RoleImplementer: impl, core.RoleReviewer: rev}
}

// stepUntil steps the supervisor until cond holds, calling check after each
// step.
func (e *env) stepUntil(what string, cond func() bool, check func()) {
	e.t.Helper()
	for i := 0; !cond(); i++ {
		if i > 2000 {
			e.t.Fatalf("%s never happened; moves %v", what, e.moves())
		}
		if _, err := e.sup.Step(context.Background()); err != nil {
			e.t.Fatal(err)
		}
		if check != nil {
			check()
		}
	}
}

// inWork counts the nodes that run, are reviewed or gated.
func (e *env) inWork(ids ...string) int {
	n := 0
	for _, id := range ids {
		switch e.nodeState(id) {
		case core.NodeRunning, core.NodeInReview, core.NodeGating:
			n++
		}
	}
	return n
}

// Two nodes without an area in common run together and never three with
// max_parallel 2; a label of one node goes out during the session of the
// other, and each effect starts one session (ADR 0028, D2).
func TestTwoNodesRunTogetherNeverThree(t *testing.T) {
	e := newEnvWith(t, envOpts{prepare: func(repo string) { maxParallel(t, repo, "2") }})
	hold := make(chan struct{})
	e.held(hold)
	second, third := e.addNode("Settings", "ui"), e.addNode("Billing", "billing")
	all := []string{e.node, second, third}

	check := func() {
		if n := e.inWork(all...); n > 2 {
			t.Fatalf("%d nodes in work; moves %v", n, e.moves())
		}
	}
	e.stepUntil("two sessions at once", func() bool { _, active := e.runtime.Peak(); return active == 2 }, check)
	for range 40 { // the third node has no slot while the others hold theirs
		if _, err := e.sup.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
		check()
	}
	if peak, active := e.runtime.Peak(); peak != 2 || active != 2 || e.inWork(all...) != 2 {
		t.Errorf("peak %d, active %d, in work %d", peak, active, e.inWork(all...))
	}
	// The label of the second node went out while its session and the first one run.
	for _, issue := range []string{"2", "3"} {
		is, err := e.tracker.Issue(context.Background(), issue)
		if err != nil {
			t.Fatal(err)
		}
		running := false
		for _, l := range is.Labels {
			running = running || l == "orch/running"
		}
		if running != (issue == "2") {
			t.Errorf("issue %s labels %v", issue, is.Labels)
		}
	}
	close(hold)
	e.drain()
	for _, id := range all {
		if s := e.nodeState(id); s != core.NodeIntegrated {
			t.Errorf("node %s is %s", id, s)
		}
	}
	if peak, _ := e.runtime.Peak(); peak != 2 || len(e.runtime.Calls()) != 6 {
		t.Errorf("peak %d, sessions %d, want 2 and 6 (two per node)", peak, len(e.runtime.Calls()))
	}
}

// Nodes of the same area never work together, whatever max_parallel is.
func TestSameAreaNeverWorksTogether(t *testing.T) {
	e := newEnvWith(t, envOpts{prepare: func(repo string) { maxParallel(t, repo, "2") }})
	e.held(nil)
	other := e.addNode("Agenda UI", "agenda")
	e.stepUntil("both integrated", func() bool {
		return e.nodeState(e.node) == core.NodeIntegrated && e.nodeState(other) == core.NodeIntegrated
	}, func() {
		if n := e.inWork(e.node, other); n > 1 {
			t.Fatalf("%d nodes of the same area in work; moves %v", n, e.moves())
		}
	})
	if peak, _ := e.runtime.Peak(); peak != 1 {
		t.Errorf("peak %d, want 1", peak)
	}
}

// A rate limit on both sessions waits minutes: the runs of the effects are
// not used up in less than a minute, and the sessions run again after it
// (ADR 0028).
func TestRateLimitOnBothSessionsWaitsMinutes(t *testing.T) {
	e := newEnvWith(t, envOpts{prepare: func(repo string) { maxParallel(t, repo, "2") }},
		step{role: core.RoleImplementer, cause: ports.CauseRateLimit}, step{role: core.RoleImplementer, cause: ports.CauseRateLimit})
	e.held(nil)
	second := e.addNode("Settings", "ui")
	e.stepUntil("both sessions rate limited", func() bool {
		_, active := e.runtime.Peak()
		return active == 0 && len(e.runtime.Calls()) == 2
	}, nil)
	for _, wait := range []time.Duration{0, 59 * time.Second} {
		e.clock.Advance(wait)
		for range 30 {
			if _, err := e.sup.Step(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if calls := len(e.runtime.Calls()); calls != 2 || e.pendingSessions() != 2 {
			t.Fatalf("after %v: %d sessions, %d session effects pending", wait, calls, e.pendingSessions())
		}
	}
	e.clock.Advance(time.Second)
	e.drain()
	for _, id := range []string{e.node, second} {
		if s := e.nodeState(id); s != core.NodeIntegrated {
			t.Errorf("node %s is %s; moves %v", id, s, e.moves())
		}
	}
}

// An unblock is accepted with max_parallel nodes in work, and the node waits
// for a free slot to run: never more than max_parallel sessions at once.
func TestUnblockWithAllSlotsTakenWaitsForASession(t *testing.T) {
	ctx := context.Background()
	test := "package agenda\n\nimport \"testing\"\n\nfunc TestList(t *testing.T) {}\n"
	e := newEnvWith(t, envOpts{prepare: func(repo string) {
		onMilestone(t, repo, map[string]string{"agenda_test.go": test}) // before: it checks out main again
		maxParallel(t, repo, "2")
	}}, step{role: core.RoleImplementer, files: work, remove: []string{"agenda_test.go"}, results: []any{implemented()}})
	e.held(nil)
	e.drain()
	proposal("agenda_test.go is a test file and was deleted")(t, e)

	hold := make(chan struct{})
	e.held(hold)
	b, c := e.addNode("Settings", "ui"), e.addNode("Billing", "billing")
	e.stepUntil("two sessions at once", func() bool { _, active := e.runtime.Peak(); return active == 2 }, nil)
	ps, err := e.db.Proposals(ctx)
	if err != nil || len(ps) != 1 {
		t.Fatalf("proposals %+v, %v", ps, err)
	}
	project, err := config.Load(filepath.Join(e.repo, ".kluzo"))
	if err != nil {
		t.Fatal(err)
	}
	if err := supervisor.DecideProposal(ctx, e.db, ids.NewGenerator(rand.Reader), e.clock, project, ps[0].ID, true, "kenny"); err != nil {
		t.Fatalf("approve with %d nodes in work: %v", e.inWork(b, c), err)
	}
	for range 40 {
		if _, err := e.sup.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, active := e.runtime.Peak(); active != 2 || e.nodeState(e.node) != core.NodeRunning {
		t.Errorf("active %d, the unblocked node is %s", active, e.nodeState(e.node))
	}
	close(hold)
	e.drain()
	for _, id := range []string{e.node, b, c} {
		if s := e.nodeState(id); s != core.NodeIntegrated {
			t.Errorf("node %s is %s; moves %v", id, s, e.moves())
		}
	}
	if peak, _ := e.runtime.Peak(); peak != 2 {
		t.Errorf("peak %d, want 2", peak)
	}
}

// Stopping Run cancels the sessions in flight and returns only when none
// is alive; their effects stay pending for the restart.
func TestStopLeavesNoSessionAlive(t *testing.T) {
	e := newEnvWith(t, envOpts{prepare: func(repo string) { maxParallel(t, repo, "2") }})
	e.held(make(chan struct{}))
	e.addNode("Settings", "ui")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.sup.Run(ctx) }()
	deadline := time.After(30 * time.Second)
	for {
		if _, active := e.runtime.Peak(); active == 2 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("Run ended: %v", err)
		case <-deadline:
			t.Fatal("the two sessions never ran")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, active := e.runtime.Peak(); active != 0 || e.pendingSessions() != 2 {
		t.Errorf("sessions alive %d, session effects pending %d", active, e.pendingSessions())
	}
}
