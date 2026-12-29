package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/docker"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
	"github.com/kennyjsa/kluzo/internal/supervisor"
	"github.com/kennyjsa/kluzo/internal/tracker/github"
)

// The workspace of a milestone on this machine (docs/contracts/data-model.md):
// ~/.local/share/kluzo/workspaces/<project>-<milestone>/ with its state.db,
// worktrees, HOMEs, caches and logs; the download cache of the project at
// ~/.local/share/kluzo/cache/<project>/.

// ErrInvalid wraps the errors of a use case caused by the configuration or
// the plan: the CLI exits 2 on them.
var ErrInvalid = errors.New("invalid configuration")

// ErrNoWorkspace means the milestone has no workspace on this machine.
var ErrNoWorkspace = errors.New("no workspace")

// Host is what the use cases read from the machine: the environment, the
// clock, the ids, the log and the way to the tracker. The zero value is the
// real machine.
type Host struct {
	Env   []string    // os.Environ when nil
	Clock clock.Clock // the system clock when nil
	IDs   *ids.Generator
	Log   *slog.Logger
	// Docker runs the docker CLI (docker in the PATH of Env when nil).
	Docker *docker.Docker
	// Connect opens the tracker of the project (Connect when nil).
	Connect func(ctx context.Context, p *config.Project, env []string) (Integrations, error)
	// BaseFiles lists the files of the base commit of the milestone, to check
	// the references (gitops.FilesAt of the repository when nil).
	BaseFiles func(ctx context.Context, repo, branch, commit string, integ Integrations) ([]string, error)
}

// Integrations are the adapters of the tracker of a project.
type Integrations struct {
	Tracker ports.Tracker
	SCM     ports.SCM
	CI      ports.CI
	// GitToken is the credential of the bot for git fetch and push.
	GitToken func(context.Context) (string, error)
	// Remote is the URL git fetches from and pushes to.
	Remote string
	// Permissions are the permissions of the bot, for kluzo doctor (nil:
	// not known).
	Permissions func() github.PermissionCheck
}

// fill returns h with the real machine where it is empty.
func (h Host) fill() Host {
	if h.Env == nil {
		h.Env = os.Environ()
	}
	if h.Clock == nil {
		h.Clock = clock.System{}
	}
	if h.IDs == nil {
		h.IDs = ids.NewGenerator(rand.Reader)
	}
	if h.Log == nil {
		h.Log = slog.New(slog.DiscardHandler)
	}
	if h.Connect == nil {
		h.Connect = Connect
	}
	if h.Docker == nil {
		h.Docker = docker.New("", h.Env)
	}
	return h
}

// getenv reads a variable of env.
func getenv(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && k == key {
			return v
		}
	}
	return ""
}

// Connect opens the tracker of the project with the credentials of the bot,
// read from the variables config.md names (security.md: never from .kluzo/).
func Connect(ctx context.Context, p *config.Project, env []string) (Integrations, error) {
	t := p.Config.Tracker
	if t.Kind != "github" {
		return Integrations{}, fmt.Errorf("tracker %q: kluzo run supports only github until the GitLab adapter implements the whole tracker port; kluzo doctor already checks it", t.Kind)
	}
	auth := github.Auth{Kind: github.AuthToken}
	switch t.Auth.Kind {
	case "github_app":
		id, key := getenv(env, t.Auth.AppIDEnv), getenv(env, t.Auth.KeyFileEnv)
		if id == "" || key == "" {
			return Integrations{}, fmt.Errorf("the GitHub App needs %s and %s", t.Auth.AppIDEnv, t.Auth.KeyFileEnv)
		}
		pem, err := os.ReadFile(key)
		if err != nil {
			return Integrations{}, fmt.Errorf("read the key of the GitHub App: %w", err)
		}
		auth.Kind, auth.PrivateKey = github.AuthGitHubApp, pem
		if _, err := fmt.Sscan(id, &auth.AppID); err != nil {
			return Integrations{}, fmt.Errorf("%s is not a number: %w", t.Auth.AppIDEnv, err)
		}
	default:
		name := t.Auth.TokenEnvName(t.Kind)
		if auth.Token = getenv(env, name); auth.Token == "" {
			return Integrations{}, fmt.Errorf("%s is not set: the token of the bot", name)
		}
	}
	a, err := github.New(ctx, github.Options{Repo: t.Repo, Auth: auth})
	if err != nil {
		return Integrations{}, err
	}
	return Integrations{Tracker: a, SCM: a, CI: a, GitToken: a.GitToken, Remote: "https://github.com/" + t.Repo + ".git",
		Permissions: a.Permissions}, nil
}

// project loads the configuration; its problems wrap ErrInvalid.
func project(dir string) (*config.Project, error) {
	p, err := config.Load(dir)
	var invalid config.Errors
	if errors.As(err, &invalid) {
		return nil, fmt.Errorf("%w:\n%w", ErrInvalid, err)
	}
	return p, err
}

// unsafeName are the characters a directory name does not keep.
var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Place is where a workspace and its project live on this machine.
type Place struct {
	ConfigDir string // the .kluzo directory, absolute
	Repo      string // the main checkout: the parent of ConfigDir
	Dir       string // the workspace directory
	Downloads string // the download cache of the project
	Milestone string // the title of the milestone
}

// PlanCopy is the copy of the plan kept in the workspace when kluzo plan read
// it from a git ref.
func (p Place) PlanCopy() string { return filepath.Join(p.Dir, "plan.yaml") }

// DB is the journal of the workspace.
func (p Place) DB() string { return supervisor.Layout{Dir: p.Dir}.DB() }

// place locates the workspace of a milestone of the project in configDir.
func place(env []string, p *config.Project, configDir, milestone string) (Place, error) {
	abs, err := filepath.Abs(configDir)
	if err != nil {
		return Place{}, err
	}
	root, err := dataRoot(env)
	if err != nil {
		return Place{}, err
	}
	name := projectName(p, abs)
	return Place{
		ConfigDir: abs, Repo: filepath.Dir(abs), Milestone: milestone,
		Dir:       filepath.Join(workspacesDir(root), name+"-"+unsafeName.ReplaceAllString(milestone, "-")),
		Downloads: downloadsDir(root, name),
	}, nil
}

// dataRoot is where Kluzo keeps the workspaces and caches of this machine:
// $XDG_DATA_HOME/kluzo, or ~/.local/share/kluzo.
func dataRoot(env []string) (string, error) {
	data := getenv(env, "XDG_DATA_HOME")
	if data == "" {
		home := getenv(env, "HOME")
		if home == "" {
			return "", errors.New("HOME is not set: the workspaces live under it")
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "kluzo"), nil
}

// workspacesDir holds the workspaces of the machine under its data root.
func workspacesDir(root string) string { return filepath.Join(root, "workspaces") }

// downloadsDir is the download cache of a project under the data root,
// shared by its workspaces (ADR 0025).
func downloadsDir(root, project string) string { return filepath.Join(root, "cache", project) }

// projectName is the name of the project in the directories of the machine:
// project.name, or the directory of the repository.
func projectName(p *config.Project, configDir string) string {
	name := p.Config.Project.Name
	if name == "" {
		name = filepath.Base(filepath.Dir(configDir))
	}
	return unsafeName.ReplaceAllString(name, "-")
}

// opened is a workspace opened by a use case: its project, its place and its
// journal, which the caller closes.
type opened struct {
	project *config.Project
	place   Place
	db      *store.DB
	snap    store.Snapshot
}

// open opens the workspace of a milestone; ErrNoWorkspace when there is none.
func open(ctx context.Context, h Host, configDir, milestone string) (*opened, error) {
	return openWith(ctx, h, configDir, milestone, store.Open)
}

// openWith is open with the way the journal is opened: store.Open to write,
// store.OpenReadOnly to only read.
func openWith(ctx context.Context, h Host, configDir, milestone string, openDB func(context.Context, string) (*store.DB, error)) (*opened, error) {
	p, err := project(configDir)
	if err != nil {
		return nil, err
	}
	pl, err := place(h.Env, p, configDir, milestone)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(pl.DB()); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w for milestone %q (run kluzo plan first)", ErrNoWorkspace, milestone)
	}
	db, err := openDB(ctx, pl.DB())
	if err != nil {
		return nil, err
	}
	snap, err := db.Snapshot(ctx)
	if err == nil && snap.Workspace == nil {
		err = fmt.Errorf("%w for milestone %q", ErrNoWorkspace, milestone)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &opened{project: p, place: pl, db: db, snap: snap}, nil
}

// created reads the workspace.created of the workspace.
func (o *opened) created(ctx context.Context) (contracts.WorkspaceCreated, error) {
	c, err := o.db.Created(ctx)
	if errors.Is(err, store.ErrNoCreated) {
		err = fmt.Errorf("%w: %w", ErrNoWorkspace, err)
	}
	return c, err
}

// requireDoctor fails with ErrDoctor unless kluzo doctor is green, before
// doing what (a resume, a retry); doctor nil means the Doctor of h.
func requireDoctor(ctx context.Context, h Host, doctor func(context.Context, string) (DoctorOutput, error), configDir, what string) error {
	if doctor == nil {
		doctor = func(ctx context.Context, dir string) (DoctorOutput, error) {
			return Doctor{Host: h}.Execute(ctx, DoctorInput{Dir: dir})
		}
	}
	out, err := doctor(ctx, configDir)
	if err != nil {
		return err
	}
	if !out.OK() {
		return fmt.Errorf("%w: run kluzo doctor and fix what it reports before %s", ErrDoctor, what)
	}
	return nil
}

// MoveWorkspace pauses or resumes the workspace of a milestone (kluzo pause,
// kluzo resume).
type MoveWorkspace struct {
	Host Host
	// Doctor runs before a resume (retomar exige kluzo doctor verde); nil
	// means the Doctor of Host.
	Doctor func(ctx context.Context, configDir string) (DoctorOutput, error)
}

// ErrRefused means the workspace or the node refuses the move in its state.
var ErrRefused = core.ErrInvalidTransition

// ErrNoAttempts means a node has no attempt left for kluzo node retry.
var ErrNoAttempts = core.ErrLimitReached

// Move is what a person may do to a running workspace.
type Move string

// The moves of a person.
const (
	Pause  Move = Move(core.TriggerPause)
	Resume Move = Move(core.TriggerResume)
)

// MoveWorkspaceInput names the workspace and what to do with it.
type MoveWorkspaceInput struct {
	ConfigDir string
	Milestone string
	Move      Move
	// BudgetUSD is the new budget of the milestone, with a resume; 0 keeps
	// it. A workspace paused for its budget resumes only with one.
	BudgetUSD float64
	// By is who resumes, a login of tracker.operators; empty: the only operator.
	By string
}

// Execute applies the trigger. A resume first needs a green doctor.
func (u MoveWorkspace) Execute(ctx context.Context, in MoveWorkspaceInput) (core.WorkspaceState, error) {
	h := u.Host.fill()
	if in.Move != Pause && in.Move != Resume {
		return "", fmt.Errorf("a person may only pause or resume, not %q", in.Move)
	}
	trigger := core.WorkspaceTrigger(in.Move)
	o, err := open(ctx, h, in.ConfigDir, in.Milestone)
	if err != nil {
		return "", err
	}
	defer func() { _ = o.db.Close() }()
	if _, err := core.NextWorkspace(o.snap.Workspace.State, trigger); err != nil {
		return o.snap.Workspace.State, fmt.Errorf("the workspace is %s: %w", o.snap.Workspace.State, err)
	}
	if in.Move == Resume {
		by := ""
		if in.BudgetUSD != 0 {
			var err error
			if by, err = operator(o.project, in.By); err != nil {
				return o.snap.Workspace.State, err
			}
		}
		if err := requireDoctor(ctx, h, u.Doctor, in.ConfigDir, "resuming"); err != nil {
			return o.snap.Workspace.State, err
		}
		if err := supervisor.ResumeWorkspace(ctx, o.db, h.IDs, h.Clock, supervisor.Resumption{BudgetUSDMicros: config.USDMicros(in.BudgetUSD), By: by}); err != nil {
			return o.snap.Workspace.State, err
		}
	} else if err := supervisor.MoveWorkspace(ctx, o.db, h.IDs, h.Clock, trigger); err != nil {
		return o.snap.Workspace.State, err
	}
	snap, err := o.db.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	return snap.Workspace.State, nil
}
