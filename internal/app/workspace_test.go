package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
	"github.com/kennyjsa/kluzo/internal/store"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// workspaceEnv is the graph env in a git repository on main, with a host
// whose tracker is the fake one.
type workspaceEnv struct {
	graphEnv
	host Host
	data string // XDG_DATA_HOME
}

// operators sets tracker.operators of the project, empty in the fixture.
func (e workspaceEnv) operators(t *testing.T, logins ...string) {
	t.Helper()
	cfg := filepath.Join(e.dir, "kluzo.yaml")
	raw, err := os.ReadFile(cfg)
	if err != nil || !strings.Contains(string(raw), "operators: []") {
		t.Fatalf("kluzo.yaml: %v", err)
	}
	list := "operators: [" + strings.Join(logins, ", ") + "]"
	if err := os.WriteFile(cfg, []byte(strings.Replace(string(raw), "operators: []", list, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newWorkspaceEnv(t *testing.T) workspaceEnv {
	t.Helper()
	e := workspaceEnv{graphEnv: newGraphEnv(t, graphPlan...), data: t.TempDir()}
	repo := filepath.Dir(e.dir)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = repo, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + repo, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	d, _ := fakeDocker(t, "", "")
	e.host = Host{
		Docker: d,
		Env:    []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "XDG_DATA_HOME=" + e.data, "USER=intruder"},
		Clock:  clock.NewManual(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)),
		Connect: func(context.Context, *config.Project, []string) (Integrations, error) {
			return Integrations{Tracker: e.tracker, SCM: fakes.NewSCM("main"), CI: fakes.NewCI(), Remote: filepath.Join(e.data, "origin.git")}, nil
		},
	}
	return e
}

// Who decides is one of tracker.operators: --by names one, and without it
// the only operator decides (plan.md).
func TestOperator(t *testing.T) {
	for _, tt := range []struct {
		ops     []string
		by      string
		want    string
		refused bool
	}{
		{[]string{"kenny"}, "", "kenny", false},
		{[]string{"kenny", "ana"}, "ana", "ana", false},
		{[]string{"Kenny"}, "kenny", "Kenny", false},
		{[]string{"kenny", "ana"}, "", "", true},
		{[]string{"kenny"}, "bob", "", true},
		{nil, "", "", true},
		{nil, "kenny", "", true},
	} {
		p := &config.Project{Config: config.Config{Tracker: config.Tracker{Operators: tt.ops}}}
		got, err := operator(p, tt.by)
		if got != tt.want || errors.Is(err, ErrNotOperator) != tt.refused {
			t.Errorf("operator(%v, %q) = %q, %v", tt.ops, tt.by, got, err)
		}
	}
}

// kluzo plan, approve, status, pause and resume on one workspace.
func TestWorkspaceCommands(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	out, err := PlanWorkspace{Host: e.host}.Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Milestone != "v0.1" || out.Nodes != 3 || !strings.HasPrefix(out.Dir, filepath.Join(e.data, "kluzo", "workspaces")) {
		t.Errorf("plan = %+v", out)
	}
	if _, err := os.Stat(filepath.Join(out.Dir, "state.db")); err != nil {
		t.Error(err)
	}
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); !errors.Is(err, ErrWorkspaceExists) {
		t.Errorf("second plan: %v", err)
	}
	st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil || st.State != string(core.WorkspaceAwaitingApproval) || st.Branch != "milestone/v0.1" || st.BranchOK != "pending" || len(st.Nodes) != 3 || st.Nodes[0].State != "planned" {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if _, err := (Status{Host: e.host}).Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v9"}); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("status of no workspace: %v", err)
	}
	if _, err := (RunWorkspace{Host: e.host}).Execute(ctx, RunWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err == nil || !strings.Contains(err.Error(), "approve") {
		t.Errorf("run before the approval: %v", err)
	}
	move := func(m Move, green bool) (core.WorkspaceState, error) {
		return MoveWorkspace{Host: e.host, Doctor: func(context.Context, string) (DoctorOutput, error) {
			if green {
				return DoctorOutput{}, nil
			}
			return DoctorOutput{Problems: []string{"git: too old"}}, nil
		}}.Execute(ctx, MoveWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1", Move: m})
	}
	if _, err := move(Pause, true); !errors.Is(err, core.ErrInvalidTransition) {
		t.Errorf("pause awaiting approval: %v", err)
	}
	// tracker.operators is empty: nobody may approve (plan.md).
	if err := (ApprovePlan{Host: e.host}).Execute(ctx, ApprovePlanInput{ConfigDir: e.dir, Milestone: "v0.1"}); !errors.Is(err, ErrNotOperator) {
		t.Fatalf("approval without operators: %v", err)
	}
	e.operators(t, "kenny")
	if err := (ApprovePlan{Host: e.host}).Execute(ctx, ApprovePlanInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	evs, _ := o.db.Events(ctx, 0, 100)
	var approved, commit bool
	for _, ev := range evs {
		approved = approved || ev.Kind == contracts.EventPlanApproved && strings.Contains(string(ev.Payload), `"by":"kenny"`)
	}
	pending, _ := o.db.PendingEffects(ctx, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 10)
	for _, f := range pending {
		commit = commit || f.Kind == string(core.EffectCommitPlan) && strings.Contains(string(f.Payload), `".kluzo/plans/v0.1.yaml"`)
	}
	if !approved || !commit || o.snap.Workspace.State != core.WorkspaceApproved {
		t.Errorf("approval: event %v, git.plan %v, state %s", approved, commit, o.snap.Workspace.State)
	}
	if err := (ApprovePlan{Host: e.host}).Execute(ctx, ApprovePlanInput{ConfigDir: e.dir, Milestone: "v0.1"}); err == nil {
		t.Error("approved twice")
	}
	// Started by the loop once the milestone branch is ready; here by hand.
	if err := supervisor.MoveWorkspace(ctx, o.db, e.host.fill().IDs, e.host.Clock, core.TriggerStart); err != nil {
		t.Fatal(err)
	}
	_ = o.db.Close()
	if s, err := move(Pause, true); err != nil || s != core.WorkspacePaused {
		t.Fatalf("pause: %s %v", s, err)
	}
	if s, err := move(Resume, false); !errors.Is(err, ErrDoctor) || s != core.WorkspacePaused {
		t.Errorf("resume with a red doctor: %s %v", s, err)
	}
	if s, err := move(Resume, true); err != nil || s != core.WorkspaceRunning {
		t.Errorf("resume: %s %v", s, err)
	}
	if _, err := move(Move(core.TriggerCancelAll), true); err == nil {
		t.Error("a person cancelled through pause/resume")
	}
}

// kluzo plan finds the milestone by its title; a title missing or repeated
// is invalid configuration, and --ref picks one of the repeated (Q62). The
// workspace starts from main on the remote, not from the local main.
func TestPlanFindsTheMilestoneByTitle(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	plan := func(title, ref string) error {
		_, err := PlanWorkspace{Host: e.host}.Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: title, Ref: ref})
		return err
	}
	if err := plan("v9", ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no milestone titled") {
		t.Errorf("unknown title: %v", err)
	}
	again := e.tracker.AddMilestone("v0.1", "a second one")
	other := e.tracker.AddMilestone("v0.2", "")
	if err := plan("v0.1", ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "--ref") {
		t.Errorf("repeated title: %v", err)
	}
	if err := plan("v0.1", other); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "titled") {
		t.Errorf("--ref of another title: %v", err)
	}
	if err := plan("v0.1", "99"); !errors.Is(err, ErrInvalid) {
		t.Errorf("--ref of no milestone: %v", err)
	}
	if again == e.milestone {
		t.Fatal("the second milestone has the ref of the first")
	}
	if err := plan("v0.1", e.milestone); err != nil {
		t.Fatalf("--ref: %v", err)
	}
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	created, err := o.created(ctx)
	if err != nil {
		t.Fatal(err)
	}
	remote, _ := fakes.NewSCM("main").BranchHead(ctx, "main")
	if created.Base != "" || created.BaseSHA != remote || created.MilestoneRef != e.milestone || created.Branch != "milestone/v0.1" {
		t.Errorf("workspace.created = %+v, want the base %s of the remote main", created, remote)
	}
}

// A plan the tracker contradicts is invalid configuration, and creates
// nothing.
func TestPlanInvalid(t *testing.T) {
	e := newWorkspaceEnv(t)
	if err := os.WriteFile(config.PlanPath(e.dir, "v0.1"), []byte("version: 1\nplan_version: 1\nmilestone: v0.1\nnodes:\n  - issue: 1\n    areas: [nope]\n    acceptance: [x]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := PlanWorkspace{Host: e.host}.Execute(context.Background(), PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("plan = %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.data, "kluzo", "workspaces")); !os.IsNotExist(err) {
		t.Error("a workspace was created")
	}
}

// The production assembly gives the supervisor every real port; with a
// required port left out, supervisor.New refuses it by name.
func TestProductionAssembly(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	h := e.host.fill()
	o, err := open(ctx, h, e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	a, err := assemble(ctx, h, o, "test")
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	a.stop()
	h.Connect = func(context.Context, *config.Project, []string) (Integrations, error) {
		return Integrations{Tracker: e.tracker, CI: fakes.NewCI(), Remote: "x"}, nil // no SCM
	}
	if _, err := assemble(ctx, h, o, "test"); err == nil || !strings.Contains(err.Error(), "SCM") {
		t.Errorf("without the SCM: %v", err)
	}
}

// kluzo effect retry: a failed effect of an active workspace goes back to
// pending, by id or with --all, only with a green doctor.
func TestRetryEffects(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	out, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, filepath.Join(out.Dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	pending, _ := db.PendingEffects(ctx, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 10)
	if len(pending) == 0 {
		t.Fatal("no effect queued by kluzo plan")
	}
	id := pending[0].ID
	if err := db.Tx(ctx, func(x *store.Tx) error { return x.FailEffect(id, "403") }); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	retry := func(in RetryEffectsInput, green bool) ([]RetriedEffect, error) {
		in.ConfigDir = e.dir
		return RetryEffects{Host: e.host, Doctor: func(context.Context, string) (DoctorOutput, error) {
			if green {
				return DoctorOutput{}, nil
			}
			return DoctorOutput{Problems: []string{"tracker permissions: the GitHub App installation lacks pull_requests: write"}}, nil
		}}.Execute(ctx, in)
	}
	st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil || len(st.Failed) != 1 || st.Failed[0].ID != id || st.Failed[0].LastError != "403" {
		t.Fatalf("status lists the failed effect: %+v, %v", st.Failed, err)
	}
	for _, in := range []RetryEffectsInput{{}, {All: true}, {ID: id, All: true, Milestone: "v0.1"}, {ID: id, Milestone: "v0.1"}} {
		if _, err := retry(in, true); !errors.Is(err, ErrRetryUsage) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	// Who retries is an operator, never $USER (plan.md).
	if _, err := retry(RetryEffectsInput{ID: id}, true); !errors.Is(err, ErrNotOperator) {
		t.Errorf("retry without operators: %v", err)
	}
	e.operators(t, "kenny", "ana")
	if _, err := retry(RetryEffectsInput{ID: id}, true); !errors.Is(err, ErrNotOperator) {
		t.Errorf("retry without --by among two operators: %v", err)
	}
	if _, err := retry(RetryEffectsInput{ID: id, By: "intruder"}, true); !errors.Is(err, ErrNotOperator) {
		t.Errorf("retry by who is not an operator: %v", err)
	}
	if _, err := retry(RetryEffectsInput{ID: "ef_nope", By: "ana"}, true); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("unknown effect: %v", err)
	}
	if _, err := retry(RetryEffectsInput{ID: id, By: "ana"}, false); !errors.Is(err, ErrDoctor) {
		t.Errorf("red doctor: %v", err)
	}
	if _, err := retry(RetryEffectsInput{All: true, Milestone: "v9", By: "ana"}, true); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("retry --all of another milestone: %v", err)
	}
	got, err := retry(RetryEffectsInput{All: true, Milestone: "v0.1", By: "ana"}, true)
	if err != nil || len(got) != 1 || got[0].ID != id || got[0].Milestone != "v0.1" || got[0].LastError != "403" {
		t.Fatalf("retry --all = %+v, %v", got, err)
	}
	if by := retriedBy(ctx, t, e); by != "ana" {
		t.Errorf("effect.retried by %q, want the operator", by)
	}
	if _, err := retry(RetryEffectsInput{All: true, Milestone: "v0.1", By: "ana"}, true); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("nothing left to retry: %v", err)
	}
}

// retriedBy is the by of the last effect.retried of the workspace of v0.1.
func retriedBy(ctx context.Context, t *testing.T, e workspaceEnv) string {
	t.Helper()
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	evs, err := o.db.Events(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	by := ""
	for _, ev := range evs {
		if ev.Kind == contracts.EventEffectRetried {
			var p contracts.EffectRetried
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				t.Fatal(err)
			}
			by = p.By
		}
	}
	return by
}

// kluzo status --follow prints the status, prints it again only after a new
// event of the journal and ends at a final state or on Ctrl-C.
func TestFollowStatus(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	in := StatusInput{ConfigDir: e.dir, Milestone: "v0.1"}
	dbPath := func() string {
		p, err := project(e.dir)
		if err != nil {
			t.Fatal(err)
		}
		pl, err := place(e.host.fill().Env, p, e.dir, "v0.1")
		if err != nil {
			t.Fatal(err)
		}
		return pl.DB()
	}()
	appended := 0
	appendEv := func(kind, payload string) {
		appended++
		db, err := store.Open(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		evs, err := db.Events(ctx, 0, 1)
		if err != nil || len(evs) == 0 {
			t.Fatal(err)
		}
		hd := evs[0].Header
		hd.ID += "x" + strconv.Itoa(appended)
		err = db.Tx(ctx, func(x *store.Tx) error {
			_, err := x.Append(store.Event{Header: hd, Kind: kind, Payload: []byte(payload)})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	t.Run("prints again only when the journal changed, ends on Ctrl-C", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		waits := 0
		wait := func(ctx context.Context) error {
			waits++
			switch waits {
			case 1, 2: // nothing changed: no new print
			case 3:
				appendEv("note.a", "{}")
			case 4:
				cancel()
			}
			return ctx.Err()
		}
		var got []StatusOutput
		err := FollowStatus{Host: e.host, Wait: wait}.Execute(cctx, in, func(s StatusOutput) error { got = append(got, s); return nil })
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || waits != 4 {
			t.Errorf("prints = %d, waits = %d, want 2 and 4", len(got), waits)
		}
	})

	t.Run("an error reading the journal after Ctrl-C ends with nil", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		wait := func(context.Context) error { cancel(); return nil } // the next LastSeq sees the ended ctx
		err := FollowStatus{Host: e.host, Wait: wait}.Execute(cctx, in, func(StatusOutput) error { return nil })
		if err != nil {
			t.Errorf("Ctrl-C: err = %v, want nil", err)
		}
	})

	t.Run("an error reading the journal that is not Ctrl-C is returned", func(t *testing.T) {
		// An append moves the journal pages into the WAL; garbage over the WAL
		// frames makes the next LastSeq read a malformed database.
		wait := func(context.Context) error {
			appendEv("note.b", "{}")
			raw, err := os.ReadFile(dbPath + "-wal")
			if err != nil {
				return err
			}
			for i := 32; i < len(raw); i++ {
				raw[i] = 0xFF
			}
			return os.WriteFile(dbPath+"-wal", raw, 0o600)
		}
		err := FollowStatus{Host: e.host, Wait: wait}.Execute(ctx, in, func(StatusOutput) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "read last seq") {
			t.Errorf("err = %v, want the LastSeq error", err)
		}
	})

	t.Run("returns nil after the first print at a final state", func(t *testing.T) {
		for _, to := range []core.WorkspaceState{core.WorkspaceCancelled, core.WorkspaceFailed, core.WorkspaceMerged, core.WorkspaceArchived} {
			st, err := Status{Host: e.host}.Execute(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			appendEv(contracts.EventWorkspaceTransition, `{"from":"`+st.State+`","to":"`+string(to)+`","reason":"test"}`)
			var got []StatusOutput
			wait := func(context.Context) error { t.Fatal("Wait called at a final state"); return nil }
			err = FollowStatus{Host: e.host, Wait: wait}.Execute(ctx, in, func(s StatusOutput) error { got = append(got, s); return nil })
			if err != nil || len(got) != 1 || got[0].State != string(to) {
				t.Errorf("%s: err = %v, prints = %+v", to, err, got)
			}
		}
	})

	t.Run("a workspace that does not exist", func(t *testing.T) {
		err := FollowStatus{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v9"}, func(StatusOutput) error { return nil })
		if !errors.Is(err, ErrNoWorkspace) {
			t.Errorf("err = %v", err)
		}
	})
}

// The error of a read ends the command with nil on Ctrl-C and is returned
// otherwise.
func TestEnded(t *testing.T) {
	boom := errors.New("boom")
	live, cancel := context.WithCancel(context.Background())
	if err := ended(live, boom); !errors.Is(err, boom) {
		t.Errorf("live ctx: err = %v, want boom", err)
	}
	cancel()
	if err := ended(live, boom); err != nil {
		t.Errorf("ended ctx: err = %v, want nil", err)
	}
}

// AC1, AC2: node.added carries the areas of the labels, and the warnings of
// the plan come back to the command.
func TestPlanRecordsTheAreasOfTheLabels(t *testing.T) {
	e := newWorkspaceEnv(t)
	if err := os.WriteFile(config.PlanPath(e.dir, "v0.1"), []byte(strings.Join(areasPlan("    areas: []", "    areas: [core]"), "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.label(t, "1", "area/store")
	e.label(t, "2", "area/store")
	out, err := PlanWorkspace{Host: e.host}.Execute(context.Background(), PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "#2") {
		t.Errorf("warnings = %v", out.Warnings)
	}
	st, err := Status{Host: e.host}.Execute(context.Background(), StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Nodes) != 3 {
		t.Fatalf("nodes = %+v", st.Nodes)
	}
	o, err := open(context.Background(), e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	want := map[string][]string{"1": {"store"}, "2": {"core"}, "3": {"shared"}}
	for _, n := range o.snap.Nodes {
		if !reflect.DeepEqual(n.Areas, want[n.IssueRef]) {
			t.Errorf("areas of #%s = %v, want %v", n.IssueRef, n.Areas, want[n.IssueRef])
		}
	}
}

// A reference that matches nothing in the base commit stops kluzo plan with
// the file, the line and the key; the ones that match pass.
func TestPlanChecksTheReferencesAgainstTheBaseCommit(t *testing.T) {
	e := newWorkspaceEnv(t)
	cfg := filepath.Join(e.dir, "kluzo.yaml")
	raw, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	refs := "\nreferences:\n  - { path: \"docs/contracts/\" }\n  - { path: \"gone/**\" }\n"
	if err := os.WriteFile(cfg, append(raw, refs...), 0o644); err != nil {
		t.Fatal(err)
	}
	var asked string
	e.host.BaseFiles = func(_ context.Context, _, branch, commit string, _ Integrations) ([]string, error) {
		asked = branch + "@" + commit
		return []string{"docs/contracts/config.md", "main.go"}, nil
	}
	_, err = PlanWorkspace{Host: e.host}.Execute(context.Background(), PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	var invalid config.Errors
	if !errors.Is(err, ErrInvalid) || !errors.As(err, &invalid) || len(invalid) != 1 {
		t.Fatalf("plan = %v", err)
	}
	if got := invalid[0]; filepath.Base(got.File) != "kluzo.yaml" || got.Line == 0 || got.Key != "references[1].path" || !strings.Contains(got.Msg, "matches nothing in the base commit") {
		t.Errorf("error = %+v", got)
	}
	if !strings.HasPrefix(asked, "main@") {
		t.Errorf("the files were read at %q, want the base commit of main", asked)
	}
	if _, err := os.Stat(filepath.Join(e.data, "kluzo", "workspaces")); !os.IsNotExist(err) {
		t.Error("a workspace was created")
	}
}

// An edge only in the plan neither stops kluzo plan nor the approval: the
// approval queues the effect that writes it to the tracker (AC1, AC2).
func TestApprovalSyncsPlanOnlyEdges(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	lines := append([]string(nil), graphPlan...)
	lines[13] = "    blocks_on: [2, 1]" // #1 → #3 is not in the tracker
	if err := os.WriteFile(filepath.Join(e.dir, "plans", "v0.1.yaml"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := PlanWorkspace{Host: e.host}.Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "#1 → #3 (blocks) is only in the plan") {
		t.Errorf("warnings = %q", out.Warnings)
	}
	e.operators(t, "kenny")
	if err := (ApprovePlan{Host: e.host}).Execute(ctx, ApprovePlanInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	pending, _ := o.db.PendingEffects(ctx, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 20)
	var got []string
	for _, f := range pending {
		if f.Kind == string(core.EffectSetDependencies) {
			_, key, _ := strings.Cut(f.IdemKey, "/") // event id / key
			got = append(got, key)
		}
	}
	if !reflect.DeepEqual(got, []string{"deps-3"}) {
		t.Errorf("set_dependencies effects = %v, want one for #3", got)
	}
}

// AC1, AC2, AC4: the status lists the areas that entered a node by
// area.deviation apart from the declared ones (an empty list for the others),
// reads the journal read-only, and --follow prints again when it is written.
func TestStatusShowsTheAreaDeviation(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	in := StatusInput{ConfigDir: e.dir, Milestone: "v0.1"}
	before, err := Status{Host: e.host}.Execute(ctx, in)
	if err != nil || len(before.Nodes) == 0 {
		t.Fatalf("status: %v, %+v", err, before)
	}
	for _, n := range before.Nodes {
		if n.AreaDeviation == nil || len(n.AreaDeviation) != 0 {
			t.Errorf("#%s: area_deviation = %#v, want an empty list", n.Issue, n.AreaDeviation)
		}
	}
	p, err := project(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := place(e.host.fill().Env, p, e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, pl.DB())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := db.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	node := snap.Nodes[0]
	evs, err := db.Events(ctx, 0, 1)
	if err != nil || len(evs) == 0 {
		t.Fatal(err)
	}
	_ = db.Close()

	var got []StatusOutput
	appended := false
	wait := func(ctx context.Context) error {
		if appended {
			return context.Canceled
		}
		appended = true
		db, err := store.Open(ctx, pl.DB())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		hd := evs[0].Header
		hd.ID += "-dev"
		body := `{"declared":["a"],"touched":["zdev","a","` + contracts.SharedArea + `","bdev"],"files":["x"]}`
		return db.Tx(ctx, func(x *store.Tx) error {
			_, err := x.Append(store.Event{Header: hd, NodeID: node.ID, Kind: contracts.EventAreaDeviation, Payload: []byte(body)})
			return err
		})
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	err = FollowStatus{Host: e.host, Wait: func(c context.Context) error {
		if err := wait(c); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		if appended && len(got) == 2 {
			cancel()
		}
		return nil
	}}.Execute(cctx, in, func(s StatusOutput) error { got = append(got, s); return nil })
	if err != nil || len(got) != 2 {
		t.Fatalf("follow: err = %v, prints = %d, want 2", err, len(got))
	}
	for _, n := range got[1].Nodes {
		want := []string{}
		if n.Issue == node.IssueRef {
			want = []string{"bdev", "zdev"}
		}
		if !reflect.DeepEqual(n.AreaDeviation, want) {
			t.Errorf("#%s: area_deviation = %v, want %v", n.Issue, n.AreaDeviation, want)
		}
		if n.Issue == node.IssueRef && slices.Contains(n.Areas, "zdev") {
			t.Errorf("declared areas %v hold the deviation", n.Areas)
		}
	}
}

// AC4: status only reads: a journal at an older schema is refused (ErrSchema)
// and left as it was, not migrated as store.Open would.
func TestStatusDoesNotMigrateTheJournal(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	p, err := project(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := place(e.host.fill().Env, p, e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join("testdata", "old-schema.db")) // schema_migrations at version 1 only
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{pl.DB() + "-wal", pl.DB() + "-shm"} {
		_ = os.Remove(f)
	}
	if err := os.WriteFile(pl.DB(), old, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if !errors.Is(err, store.ErrSchema) {
		t.Errorf("err = %v, want ErrSchema", err)
	}
	if after, err := os.ReadFile(pl.DB()); err != nil || !bytes.Equal(after, old) {
		t.Errorf("the journal changed (%v)", err)
	}
}

// AC2, AC3: kluzo status shows the pause for the budget, and kluzo resume
// needs --budget then: without it, or with a person who is no operator, the
// workspace stays paused; with it, the budget is journaled with who raised it.
func TestResumeAfterTheBudgetPause(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	if _, err := (PlanWorkspace{Host: e.host}).Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	e.operators(t, "kenny")
	if err := (ApprovePlan{Host: e.host}).Execute(ctx, ApprovePlanInput{ConfigDir: e.dir, Milestone: "v0.1"}); err != nil {
		t.Fatal(err)
	}
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	for _, trigger := range []core.WorkspaceTrigger{core.TriggerStart, core.TriggerBudget} {
		if err := supervisor.MoveWorkspace(ctx, o.db, e.host.fill().IDs, e.host.Clock, trigger); err != nil {
			t.Fatal(err)
		}
	}
	_ = o.db.Close()
	st, err := Status{Host: e.host}.Execute(ctx, StatusInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil || st.State != string(core.WorkspacePaused) || st.PauseReason != "budget" {
		t.Fatalf("status = %+v, %v", st, err)
	}
	green := func(context.Context, string) (DoctorOutput, error) { return DoctorOutput{}, nil }
	resume := func(in MoveWorkspaceInput) (core.WorkspaceState, error) {
		in.ConfigDir, in.Milestone, in.Move = e.dir, "v0.1", Resume
		return MoveWorkspace{Host: e.host, Doctor: green}.Execute(ctx, in)
	}
	if s, err := resume(MoveWorkspaceInput{}); !errors.Is(err, supervisor.ErrBudgetRequired) || !strings.Contains(err.Error(), "--budget") || s != core.WorkspacePaused {
		t.Errorf("resume without --budget: %s %v", s, err)
	}
	if _, err := resume(MoveWorkspaceInput{BudgetUSD: 5, By: "mallory"}); !errors.Is(err, ErrNotOperator) {
		t.Errorf("resume by a stranger: %v", err)
	}
	if s, err := resume(MoveWorkspaceInput{BudgetUSD: 5}); err != nil || s != core.WorkspaceRunning {
		t.Fatalf("resume with --budget: %s %v", s, err)
	}
	rep, err := Report{Host: e.host}.Execute(ctx, ReportInput{ConfigDir: e.dir, Milestone: "v0.1"})
	if err != nil || len(rep.BudgetRaises) != 1 || rep.BudgetRaises[0].By != "kenny" || rep.BudgetRaises[0].USD != 5 || rep.BudgetUSD != 5 {
		t.Errorf("report = %+v, %v", rep.BudgetRaises, err)
	}
}

// With base: in the plan, the workspace starts from the head of the branch of
// that milestone, once its workspace is ready to merge or merged, and says
// where it is otherwise; without it, main (AC1-AC3 of the base).
func TestPlanStartsFromAReadyMilestone(t *testing.T) {
	ctx := context.Background()
	e := newWorkspaceEnv(t)
	scm := fakes.NewSCM("main")
	if _, err := scm.EnsureBranch(ctx, "milestone/v0.1", "main"); err != nil {
		t.Fatal(err)
	}
	baseHead, err := scm.Commit("milestone/v0.1")
	if err != nil {
		t.Fatal(err)
	}
	e.host.Connect = func(context.Context, *config.Project, []string) (Integrations, error) {
		return Integrations{Tracker: e.tracker, SCM: scm, CI: fakes.NewCI(), Remote: filepath.Join(e.data, "origin.git")}, nil
	}
	ms := e.tracker.AddMilestone("v0.2", "")
	if _, err := e.tracker.CreateIssue(ctx, ports.NewIssue{Title: "issue 5", MilestoneRef: ms}, "k5"); err != nil {
		t.Fatal(err)
	}
	planText := "version: 1\nplan_version: 1\nmilestone: v0.2\nbase: v0.1\nnodes:\n  - issue: 5\n    acceptance: [ships]\n"
	if err := os.WriteFile(config.PlanPath(e.dir, "v0.2"), []byte(planText), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := func(title string) error {
		_, err := PlanWorkspace{Host: e.host}.Execute(ctx, PlanWorkspaceInput{ConfigDir: e.dir, Milestone: title})
		return err
	}
	if err := plan("v0.2"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no workspace") {
		t.Fatalf("base without workspace: %v", err)
	}
	if err := plan("v0.1"); err != nil {
		t.Fatal(err)
	}
	if err := plan("v0.2"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "is awaiting_approval") {
		t.Fatalf("base not ready: %v", err)
	}
	o, err := open(ctx, e.host.fill(), e.dir, "v0.1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []core.WorkspaceTrigger{core.TriggerPlanApproved, core.TriggerStart, core.TriggerAllIntegrated, core.TriggerClosingDone} {
		if err := supervisor.MoveWorkspace(ctx, o.db, e.host.fill().IDs, e.host.Clock, tr); err != nil {
			t.Fatal(err)
		}
	}
	_ = o.db.Close()
	if err := plan("v0.2"); err != nil {
		t.Fatalf("base ready to merge: %v", err)
	}
	o, err = open(ctx, e.host.fill(), e.dir, "v0.2")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.db.Close() }()
	created, err := o.created(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if created.Base != "v0.1" || created.BaseSHA != baseHead || created.Branch != "milestone/v0.2" {
		t.Errorf("workspace.created = %+v, want the base v0.1 at %s", created, baseHead)
	}
}
