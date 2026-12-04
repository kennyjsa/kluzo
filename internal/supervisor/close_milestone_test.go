package supervisor_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// closeCalls wraps a tracker: it counts CloseMilestone and may fail it. A
// failure that follows the real call is a crash after the effect took place.
type closeCalls struct {
	ports.Tracker
	calls int
	fail  func(call int) (err error, afterwards bool)
}

func (c *closeCalls) CloseMilestone(ctx context.Context, ref string) error {
	c.calls++
	if c.fail == nil {
		return c.Tracker.CloseMilestone(ctx, ref)
	}
	err, afterwards := c.fail(c.calls)
	if err == nil {
		return c.Tracker.CloseMilestone(ctx, ref)
	}
	if afterwards {
		_ = c.Tracker.CloseMilestone(ctx, ref)
	}
	return err
}

// mergedEnv drives a workspace with one integrated node to the human merge on
// main, with tracker.close_milestone failing as fail says (nil: never), and
// returns the environment and the counting tracker.
func mergedEnv(t *testing.T, fail func(int) (error, bool)) (*env, *closeCalls) {
	t.Helper()
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	wrap := &closeCalls{Tracker: e.tracker, fail: fail}
	e.sup = build(t, e.dir, deps{db: e.db, clock: e.clock, ids: ids.NewGenerator(rand.Reader), tracker: wrap, runtime: e.runtime,
		gates: e.gates, notifier: e.notifier, scm: e.scm, docker: e.docker}, e.issue)
	e.pushNodeBranch()
	e.drain()
	snap, err := e.db.Snapshot(context.Background())
	if err != nil || snap.Workspace.State != core.WorkspaceReadyToMerge {
		t.Fatalf("workspace %v, %v", snap.Workspace, err)
	}
	if wrap.calls != 0 {
		t.Fatalf("the milestone was closed before the merge: %d calls", wrap.calls)
	}
	e.pushNodeBranch()
	if err := e.scm.Merge(snap.Workspace.PR.Ref); err != nil {
		t.Fatal(err)
	}
	e.drain()
	return e, wrap
}

func (e *env) milestoneState() string {
	e.t.Helper()
	m, err := e.tracker.Milestone(context.Background(), "1")
	if err != nil {
		e.t.Fatal(err)
	}
	return m.State
}

// The merge on main with every node integrated closes the tracker milestone,
// once, and the cleanup of the workspace runs as before (AC4).
func TestMergeClosesTheTrackerMilestone(t *testing.T) {
	e, wrap := mergedEnv(t, nil)
	if wrap.calls != 1 || e.milestoneState() != "closed" {
		t.Errorf("CloseMilestone calls %d, milestone %s; want 1 and closed", wrap.calls, e.milestoneState())
	}
	if e.git(e.bare(), "for-each-ref", "refs/heads/milestone/v1") != "" || len(e.events(contracts.EventEffectFailed)) != 0 {
		t.Errorf("cleanup did not run, or an effect failed: %d", len(e.events(contracts.EventEffectFailed)))
	}
}

// A crash after the tracker closed the milestone but before the effect was
// recorded runs it again: the repeat changes nothing and is a success (AC4).
func TestCloseMilestoneRepeatedAfterACrash(t *testing.T) {
	e, wrap := mergedEnv(t, func(call int) (error, bool) {
		if call == 1 {
			return errors.New("connection reset"), true
		}
		return nil, false
	})
	if wrap.calls != 2 || e.milestoneState() != "closed" || len(e.events(contracts.EventEffectFailed)) != 0 {
		t.Errorf("calls %d, milestone %s, failed %d; want 2, closed, 0", wrap.calls, e.milestoneState(), len(e.events(contracts.EventEffectFailed)))
	}
}

// A close that keeps failing follows the outbox policy (it ends failed, with
// effect.failed and a notification) and does not hold back cleanup.workspace
// (AC4).
func TestCloseMilestoneFailureDoesNotBlockTheCleanup(t *testing.T) {
	e, wrap := mergedEnv(t, func(int) (error, bool) { return fmt.Errorf("denied: %w", ports.ErrPermanent), false })
	failed := e.events(contracts.EventEffectFailed)
	if len(failed) != 1 || wrap.calls != 1 || e.milestoneState() != "open" {
		t.Fatalf("effect.failed %d, calls %d, milestone %s; want 1, 1, open", len(failed), wrap.calls, e.milestoneState())
	}
	if e.git(e.bare(), "for-each-ref", "refs/heads/milestone/v1") != "" {
		t.Error("cleanup.workspace did not run")
	}
}
