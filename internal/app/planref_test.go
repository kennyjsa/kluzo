package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/core"
)

// planRefRepo gives the project an origin with branches whose plan file differs
// from the checkout's, and returns a runner of git in the checkout.
func planRefRepo(t *testing.T, e workspaceEnv) func(args ...string) string {
	t.Helper()
	repo := filepath.Dir(e.dir)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir, cmd.Env = repo, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + repo, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin := filepath.Join(e.data, "origin.git")
	run("init", "-q", "--bare", origin)
	run("remote", "add", "origin", origin)
	run("push", "-q", "origin", "main")
	return run
}

// publishPlan writes the plan file with the first acceptance criterion changed
// on the branch of the origin and returns the commit.
func publishPlan(t *testing.T, e workspaceEnv, run func(...string) string, branch, criterion string) string {
	t.Helper()
	file := filepath.Join(e.dir, "plans", "v0.1.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	run("checkout", "-q", "-B", branch, "main")
	if err := os.WriteFile(file, []byte(strings.Replace(string(raw), "persists", criterion, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	run("commit", "-q", "-am", "plan "+criterion)
	run("push", "-q", "-f", "origin", branch)
	sha := run("rev-parse", "HEAD")
	run("checkout", "-q", "main")
	return sha
}

// kluzo plan --plan-ref reads the plan file from the ref and the project
// configuration from the checkout; the journal records the ref, the commit and
// the hash; status shows them; a ref that moves later changes neither the
// approval nor the run (AC1, AC2, AC3).
func TestPlanReadsThePlanFromARef(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	run := planRefRepo(t, e)
	e.operators(t, "kenny")
	run("commit", "-q", "-am", "operators")
	run("push", "-q", "origin", "main")
	sha := publishPlan(t, e, run, "plan/v1", "persists from the ref")
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1", PlanRef: "plan/v1"}); err != nil {
		t.Fatal(err)
	}
	st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil || !strings.HasPrefix(st.PlanSource, "plan/v1 @ "+sha[:12]+" (sha256 ") {
		t.Fatalf("status plan source = %q, %v", st.PlanSource, err)
	}
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	created, err := o.created(ctx)
	_ = o.db.Close()
	if err != nil || created.PlanSource == nil || created.PlanSource.SHA != sha || created.PlanSource.Ref != "plan/v1" {
		t.Fatalf("created = %+v, %v", created, err)
	}
	want := sha256.Sum256([]byte(run("show", sha+":.kluzo/plans/v0.1.yaml") + "\n"))
	if created.PlanSource.Hash != hex.EncodeToString(want[:]) {
		t.Errorf("hash = %s, want %x", created.PlanSource.Hash, want)
	}
	// The ref moves after the plan: the approval and the run still use what was planned.
	publishPlan(t, e, run, "plan/v1", "persists after the move")
	if err := (ApprovePlan{Host: e.host}).Execute(ctx, ApprovePlanInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	o, err = open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	pending, _ := o.db.PendingEffects(ctx, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 10)
	var committed string
	for _, f := range pending {
		if f.Kind == string(core.EffectCommitPlan) {
			committed = string(f.Payload)
		}
	}
	if !strings.Contains(committed, "persists from the ref") || strings.Contains(committed, "after the move") {
		t.Errorf("the committed plan is not the one planned: %s", committed)
	}
	loaded, err := loadedPlan(o.place, created)
	if err != nil {
		t.Fatal(err)
	}
	crit := planCriteria(loaded)
	if crit["1"][0].Text != "persists from the ref" {
		t.Errorf("criteria = %v", crit)
	}
}

// A full commit id works as the ref, and the plan file of the checkout is not
// touched (AC1).
func TestPlanReadsThePlanFromACommit(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	run := planRefRepo(t, e)
	sha := publishPlan(t, e, run, "plan/v1", "persists by commit")
	before, _ := os.ReadFile(filepath.Join(e.dir, "plans", "v0.1.yaml"))
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1", PlanRef: sha}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(e.dir, "plans", "v0.1.yaml"))
	if !bytes.Equal(before, after) {
		t.Error("the plan file of the checkout changed")
	}
	st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil || !strings.HasPrefix(st.PlanSource, sha+" @ "+sha[:12]) {
		t.Errorf("plan source = %q, %v", st.PlanSource, err)
	}
}

// A ref that does not exist and a ref without the plan file leave with a clear
// error and create no workspace (AC4).
func TestPlanRefErrors(t *testing.T) {
	e := newWorkspaceEnv(t)
	run := planRefRepo(t, e)
	run("checkout", "-q", "-b", "nofile")
	run("rm", "-q", filepath.Join(e.dir, "plans", "v0.1.yaml"))
	run("commit", "-q", "-m", "no plan")
	run("push", "-q", "origin", "nofile")
	run("checkout", "-q", "main")
	for _, ref := range []string{"nope", "nofile"} {
		_, err := PlanWorkspace{Host: e.host}.Execute(context.Background(), PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1", PlanRef: ref})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), `cannot read the plan from ref "`+ref+`"`) {
			t.Errorf("ref %s: %v", ref, err)
		}
	}
	if _, err := os.Stat(filepath.Join(e.data, "kluzo", "workspaces")); !os.IsNotExist(err) {
		t.Error("a workspace was created")
	}
}

// The copy of the plan kept in the workspace is checked against the hash of the
// journal: a copy that changed is not approved (AC3).
func TestApproveRefusesAChangedPlanCopy(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	run := planRefRepo(t, e)
	e.operators(t, "kenny")
	run("commit", "-q", "-am", "operators")
	run("push", "-q", "origin", "main")
	publishPlan(t, e, run, "plan/v1", "persists from the ref")
	out, err := PlanWorkspace{Host: e.host}.Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1", PlanRef: "plan/v1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out.Dir, "plan.yaml"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (ApprovePlan{Host: e.host}).Execute(ctx, ApprovePlanInput{ConfigDir: e.dir, Milestone: "v0.1"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("approve = %v", err)
	}
}

// The tag of the plan must be a valid git tag name that the remote does not
// have yet; a free tag lets the plan through and reaches the run.
func TestPlanChecksTheTag(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	run := planRefRepo(t, e)
	file := filepath.Join(e.dir, "plans", "v0.1.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	withTag := func(tag string) {
		t.Helper()
		text := strings.Replace(string(raw), "milestone: v0.1\n", "milestone: v0.1\ntag: \""+tag+"\"\ntag_message: Release\n", 1)
		if text == string(raw) {
			t.Fatalf("no milestone line in %s", raw)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan := func() error {
		_, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
		return err
	}
	withTag("not a tag")
	if err := plan(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "valid git tag") {
		t.Errorf("invalid name: %v", err)
	}
	run("tag", "v0.2.0-f", "main")
	run("push", "-q", "origin", "v0.2.0-f")
	withTag("v0.2.0-f")
	if err := plan(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("existing tag: %v", err)
	}
	withTag("v0.3.0")
	if err := plan(); err != nil {
		t.Fatalf("free tag: %v", err)
	}
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	created, err := o.created(ctx)
	_ = o.db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if p, err := loadedPlan(o.place, created); err != nil || p.Tag != "v0.3.0" || p.TagMessage != "Release" {
		t.Errorf("loaded plan tag = %+v, %v", p, err)
	}
}
