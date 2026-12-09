package supervisor_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// syncs decodes the milestone.synced events.
func (e *env) syncs() []contracts.MilestoneSynced {
	e.t.Helper()
	var out []contracts.MilestoneSynced
	for _, ev := range e.events(contracts.EventMilestoneSynced) {
		var p contracts.MilestoneSynced
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// A hotfix pushed to main enters the milestone before the next integration:
// a merge commit "sync main <sha7>", the full gates on it, the push of the
// milestone, milestone.synced with the three commits, and then the node is
// rebased on the new tip and integrated.
func TestHotfixOnMainEntersBeforeTheNextIntegration(t *testing.T) {
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	before := e.git(e.bare(), "rev-parse", "milestone/v1")
	main := e.pushTo("main", map[string]string{"HOTFIX.md": "fix\n"})
	e.drain()
	n, _ := e.nodeRow()
	syncs := e.syncs()
	if n.State != core.NodeIntegrated || len(syncs) != 1 {
		t.Fatalf("node %s, syncs %v, moves %v", n.State, syncs, e.moves())
	}
	s := syncs[0]
	if s.BeforeSHA != before || s.MainSHA != main || e.git(e.repo, "log", "-1", "--format=%s", s.AfterSHA) != "sync main "+main[:7] {
		t.Errorf("milestone.synced = %+v, before %s main %s", s, before, main)
	}
	if parents := strings.Fields(e.git(e.repo, "rev-list", "--parents", "-n", "1", s.AfterSHA)); len(parents) != 3 || parents[1] != before || parents[2] != main {
		t.Errorf("sync parents = %v", parents)
	}
	if got := e.git(e.repo, "show", n.MergedSHA+":HOTFIX.md"); got != "fix" {
		t.Errorf("HOTFIX.md at the merge = %q", got)
	}
	// The node was rebased on the new tip, after the full gates ran on it.
	var rebased contracts.MergeRebased
	_ = json.Unmarshal(e.events(contracts.EventMergeRebased)[0].Payload, &rebased)
	if rebased.BaseSHA != s.AfterSHA {
		t.Errorf("rebased on %s, want the sync %s", rebased.BaseSHA, s.AfterSHA)
	}
	ran := false
	for _, run := range e.gates.Runs() {
		ran = ran || run.SHA == s.AfterSHA
	}
	if !ran {
		t.Errorf("no gate ran on the sync commit %s: %+v", s.AfterSHA, e.gates.Runs())
	}
	if e.git(e.bare(), "rev-parse", "milestone/v1") != n.MergedSHA || e.git(e.bare(), "merge-base", "--is-ancestor", s.AfterSHA, n.MergedSHA) != "" {
		t.Error("the sync is not in the pushed milestone")
	}
	if e.git(e.bare(), "rev-parse", "main") != main {
		t.Error("main was written")
	}
}

// With nothing new on main, no commit and no gate run for the sync.
func TestMainWithoutNewsMakesNoSync(t *testing.T) {
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	e.drain()
	n, _ := e.nodeRow()
	if n.State != core.NodeIntegrated || len(e.syncs()) != 0 || len(e.events(contracts.EventMilestoneSyncFailed)) != 0 {
		t.Fatalf("node %s, syncs %v", n.State, e.syncs())
	}
	if log := e.git(e.repo, "log", "--format=%s", "milestone/v1"); strings.Contains(log, "sync main") {
		t.Errorf("a sync commit was made:\n%s", log)
	}
	if runs := e.gates.Runs(); len(runs) != 2 {
		t.Errorf("gate runs = %+v, want the two of the node flow", runs)
	}
}

// A conflict of main with the milestone leaves the milestone as it was: the
// workspace pauses with the event and a notification that names the files,
// and the node is not integrated.
func TestMainConflictPausesWithoutTouchingTheMilestone(t *testing.T) {
	e := newEnv(t, impl(implemented()), rev(reviewed(true, nil)))
	tip := e.pushToMilestone(map[string]string{"CONFLICT.md": "milestone\n"})
	e.pushTo("main", map[string]string{"CONFLICT.md": "main\n"})
	e.drain()
	n, _ := e.nodeRow()
	snap, err := e.db.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n.State != core.NodeIntegrating || snap.Workspace.State != core.WorkspacePaused || len(e.syncs()) != 0 {
		t.Fatalf("node %s, workspace %s, syncs %v", n.State, snap.Workspace.State, e.syncs())
	}
	failed := e.events(contracts.EventMilestoneSyncFailed)
	var p contracts.MilestoneSyncFailed
	if len(failed) != 1 || json.Unmarshal(failed[0].Payload, &p) != nil || p.Cause != contracts.SyncConflict || len(p.Files) != 1 || p.Files[0] != "CONFLICT.md" {
		t.Fatalf("milestone.sync_failed = %+v", failed)
	}
	if !sentContains(e.notifier.Sent(), "CONFLICT.md") {
		t.Errorf("notifications = %+v", e.notifier.Sent())
	}
	if e.git(e.bare(), "rev-parse", "milestone/v1") != tip || e.git(e.repo, "rev-parse", "milestone/v1") != tip {
		t.Error("the milestone moved")
	}
}

func sentContains(sent []ports.Notification, s string) bool {
	for _, n := range sent {
		if strings.Contains(n.Body, s) {
			return true
		}
	}
	return false
}

// A red gate after the sync pauses the workspace without integrating the node
// and leaves the milestone as it was; once the gates are green, the resume
// brings main in and the integration goes on.
func TestRedGateAfterTheSyncPausesAndTheResumeSyncsAgain(t *testing.T) {
	var e *env
	red := true
	e = newEnvWith(t, envOpts{gates: func(string, string) ports.Gates {
		return gatesFunc(func(ctx context.Context, run ports.GateRun) (ports.GateResult, error) {
			if red && strings.HasPrefix(e.git(run.Workdir, "log", "-1", "--format=%s"), "sync main") {
				return ports.GateResult{State: ports.GateFailed}, nil
			}
			return e.gates.Run(ctx, run)
		})
	}}, impl(implemented()), rev(reviewed(true, nil)))
	tip := e.git(e.bare(), "rev-parse", "milestone/v1")
	e.pushTo("main", map[string]string{"HOTFIX.md": "fix\n"})
	e.drain()
	n, _ := e.nodeRow()
	snap, err := e.db.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n.State != core.NodeIntegrating || snap.Workspace.State != core.WorkspacePaused || len(e.syncs()) != 0 {
		t.Fatalf("node %s, workspace %s, syncs %v", n.State, snap.Workspace.State, e.syncs())
	}
	var p contracts.MilestoneSyncFailed
	failed := e.events(contracts.EventMilestoneSyncFailed)
	if len(failed) != 1 || json.Unmarshal(failed[0].Payload, &p) != nil || p.Cause != contracts.SyncGates || p.Detail == "" {
		t.Fatalf("milestone.sync_failed = %+v", failed)
	}
	if e.git(e.bare(), "rev-parse", "milestone/v1") != tip || e.git(e.repo, "rev-parse", "milestone/v1") != tip {
		t.Error("the milestone moved")
	}

	red = false
	if err := supervisor.MoveWorkspace(context.Background(), e.db, ids.NewGenerator(rand.Reader), e.clock, core.TriggerResume); err != nil {
		t.Fatal(err)
	}
	e.drain()
	if n, _ = e.nodeRow(); n.State != core.NodeIntegrated || len(e.syncs()) != 1 {
		t.Fatalf("after the resume: node %s, syncs %v", n.State, e.syncs())
	}
}
