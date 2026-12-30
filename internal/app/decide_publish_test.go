package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// kluzo node cancel pushes the branch of the node before it records the
// cancel: a failed push leaves the node as it was.
func TestNodeCancelPushesTheBranch(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	e.operators(t, "kenny")
	repo := filepath.Dir(e.dir)
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + repo, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	branch, err := supervisor.BranchOfIssue(ctx, o.db, o.project, "3")
	if err != nil {
		t.Fatal(err)
	}
	_ = o.db.Close()
	run(repo, "branch", branch)
	cancel := func() (DecideNodeOutput, error) {
		return DecideNode{Host: e.host}.Execute(ctx, DecideNodeInput{ConfigDir: e.dir, Issue: "3", Action: NodeCancel})
	}
	state := func() core.NodeState {
		t.Helper()
		ws, err := journalsOf(ctx, e.host.fill(), o.project, e.dir)
		if err != nil || len(ws) != 1 {
			t.Fatalf("journals: %v %v", ws, err)
		}
		return ws[0].Nodes["3"]
	}
	before := state()

	// The remote does not exist: the push fails, the node keeps its state.
	if out, err := cancel(); err == nil || out.Published != "" {
		t.Fatalf("cancel with a failing push = %+v, %v", out, err)
	}
	if got := state(); got != before {
		t.Errorf("node state after the failed push = %v, was %v", got, before)
	}

	// With the remote there, the branch is published and the node cancelled.
	remote := filepath.Join(e.data, "origin.git")
	run(e.data, "init", "-q", "--bare", remote)
	out, err := cancel()
	if err != nil || out.Published != branch {
		t.Fatalf("cancel = %+v, %v; want the branch %s", out, err, branch)
	}
	if got, want := run(remote, "rev-parse", "refs/heads/"+branch), run(repo, "rev-parse", "refs/heads/"+branch); got != want {
		t.Errorf("remote branch = %s, want %s", got, want)
	}
	if got := state(); got == before {
		t.Errorf("node state = %v after the cancel, was %v", got, before)
	}
}
