package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kennyjsa/kluzo/internal/codemap/lsp"
	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/gates"
	"github.com/kennyjsa/kluzo/internal/gitops"
	"github.com/kennyjsa/kluzo/internal/mcp"
	notifylog "github.com/kennyjsa/kluzo/internal/notify/log"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/hostcred"
	"github.com/kennyjsa/kluzo/internal/platform/sessionenv"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/runtime/claudecode"
	"github.com/kennyjsa/kluzo/internal/runtime/opencode"
	"github.com/kennyjsa/kluzo/internal/store"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// assembled is the supervisor of a workspace with what must be stopped when
// it ends.
type assembled struct {
	sup  *supervisor.Supervisor
	stop func()
}

// assemble is the production assembly of the supervisor, the only one: every
// port is the real adapter. supervisor.New refuses it when a required
// dependency is left out.
func assemble(ctx context.Context, h Host, o *opened, version string) (*assembled, error) {
	integ, err := h.Connect(ctx, o.project, h.Env)
	if err != nil {
		return nil, err
	}
	created, err := o.created(ctx)
	if err != nil {
		return nil, err
	}
	plan, err := loadedPlan(o.place, created)
	if err != nil {
		return nil, err
	}
	layout := supervisor.Layout{Dir: o.place.Dir}
	cred := modelCredential(h.Env)
	rt := o.project.Config.Runtimes[config.ClaudeCode]
	git := gitops.New(gitops.Config{ParentEnv: h.Env})
	runtime := claudecode.New(claudecode.Config{Bin: rt.Bin, MinVersion: rt.MinVersion, Home: layout.SessionsHome(),
		ConfigDir: layout.SessionFiles(), LogDir: layout.SessionLogs(), ParentEnv: h.Env, EnvAllow: rt.EnvAllow,
		Credential: cred, Secrets: []string{cred.Value}, Clock: h.Clock})
	others := map[string]ports.Runtime{}
	if oc, ok := o.project.Config.Runtimes[config.OpenCode]; ok {
		others[opencode.Name] = newOpenCode(oc, h.Env, layout.SessionsHome(), layout.SessionLogs(), h.Clock)
	}
	srv := mcp.New(&supervisor.Recorder{DB: o.db, Clock: h.Clock, IDs: h.IDs, Log: h.Log}, rand.Reader, version)
	if err := srv.Start(); err != nil {
		return nil, err
	}
	stop := func() { _ = srv.Shutdown(context.Background()) }
	var codeMap ports.CodeMapper
	if cm := o.project.Config.CodeMap; cm.Adapter == "lsp" {
		m := lsp.New(lsp.Config{Repo: o.place.Repo, Dir: filepath.Join(o.place.Dir, "codemap"), Env: h.Env, Exclude: cm.Exclude})
		codeMap = m
		stop = func() { m.Close(); _ = srv.Shutdown(context.Background()) }
	}
	sup, err := supervisor.New(supervisor.Deps{
		DB: o.db, Clock: h.Clock, IDs: h.IDs, Log: h.Log,
		Tracker: integ.Tracker, SCM: integ.SCM, GitToken: integ.GitToken,
		Runtime:  runtime,
		Others:   others,
		MCP:      srv,
		CodeMap:  codeMap,
		Git:      git,
		Gates:    gates.New(gates.Config{LogDir: layout.GateLogs(), CI: integ.CI, Secrets: []string{cred.Value}}),
		Notifier: notifylog.New(h.Log),
		Docker:   h.Docker,
		Nonce:    nonce,
		HostCredentials: func(ctx context.Context) ([]string, error) {
			return sessionHostCredentials(ctx, h.Env, git.HostCredentialHelpers, runtime.HostLogin)
		},
	}, supervisor.Config{
		Project: o.project, Workspace: created.ID, Milestone: o.place.Milestone, Repo: o.place.Repo, Remote: integ.Remote,
		Branch: created.Branch, Dir: o.place.Dir, Downloads: o.place.Downloads, ParentEnv: h.Env, Criteria: planCriteria(plan), Tag: plan.Tag, TagMessage: plan.TagMessage, Version: version,
	})
	if err != nil {
		stop()
		return nil, err
	}
	return &assembled{sup: sup, stop: stop}, nil
}

// sessionHostCredentials are the credentials of the host checked before each
// session (ADR 0020, Q67): those hostcred finds, and a CLI logged in without
// the credential variables of Kluzo.
func sessionHostCredentials(ctx context.Context, env []string, helpers func(context.Context, string, string) ([]string, error),
	hostLogin func(context.Context) (bool, error)) ([]string, error) {
	found, err := hostcred.Check(ctx, env, helpers)
	if err != nil {
		return nil, err
	}
	login, err := hostLogin(ctx)
	if err != nil {
		return nil, err
	}
	if login {
		found = append(found, hostLoginFinding(config.ClaudeCode))
	}
	return found, nil
}

// hostLoginFinding names a harness logged in without the credential
// variables of Kluzo.
func hostLoginFinding(h config.Harness) string {
	return string(h) + " is logged in without CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY (a login of the host)"
}

// nonce is the envelope nonce of a prompt: 8 random hex digits.
func nonce() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// loadedPlan reads the plan of the workspace: the copy it was created from
// when it came from a git ref, the file of the checkout otherwise.
func loadedPlan(pl Place, created contracts.WorkspaceCreated) (*config.Plan, error) {
	text, err := planCopy(pl, created)
	if err != nil {
		return nil, err
	}
	var plan *config.Plan
	if text.source != nil {
		plan, err = config.ParsePlan(text.file, text.data, pl.Milestone)
	} else {
		plan, err = config.LoadPlan(pl.ConfigDir, pl.Milestone)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return plan, nil
}

// planCriteria are the acceptance criteria of each node, AC1..n in the order
// of the plan (ADR 0023).
func planCriteria(plan *config.Plan) map[string][]core.Criterion {
	out := map[string][]core.Criterion{}
	for _, n := range plan.Nodes {
		for i, text := range n.Acceptance {
			ref := strconv.Itoa(n.Issue)
			out[ref] = append(out[ref], core.Criterion{ID: "AC" + strconv.Itoa(i+1), Text: text})
		}
	}
	return out
}

// RunWorkspace runs the workspace of a milestone until it is over or ctx
// ends (kluzo run): what was in flight stays in the outbox for the next run.
type RunWorkspace struct {
	Host    Host
	Version string
}

// RunWorkspaceInput names the workspace.
type RunWorkspaceInput struct{ ConfigDir, Milestone string }

// Execute runs the supervisor of the workspace and returns its state when it
// stops.
func (u RunWorkspace) Execute(ctx context.Context, in RunWorkspaceInput) (core.WorkspaceState, error) {
	h := u.Host.fill()
	o, err := open(ctx, h, in.ConfigDir, in.Milestone)
	if err != nil {
		return "", err
	}
	defer func() { _ = o.db.Close() }()
	if s := o.snap.Workspace.State; s == core.WorkspaceAwaitingApproval || s == core.WorkspaceRefining {
		return s, fmt.Errorf("the workspace is %s: approve the plan first (kluzo approve %s)", s, in.Milestone)
	}
	a, err := assemble(ctx, h, o, u.Version)
	if err != nil {
		return o.snap.Workspace.State, err
	}
	defer a.stop()
	if err := a.sup.Run(ctx); err != nil {
		return "", err
	}
	snap, err := o.db.Snapshot(context.WithoutCancel(ctx))
	if err != nil {
		return "", err
	}
	return snap.Workspace.State, nil
}

// RunActive runs every workspace of the project that is not closed
// (kluzo run --active), each with its own log, so a restarted runner picks
// them all up with one command.
type RunActive struct {
	Host    Host
	Version string
	// Run runs one workspace with the host given (RunWorkspace when nil).
	Run func(ctx context.Context, h Host, in RunWorkspaceInput) (core.WorkspaceState, error)
}

// ActiveResult is how one workspace ended.
type ActiveResult struct {
	Milestone string
	State     core.WorkspaceState
	Err       error
}

// runnable reports whether kluzo run takes the workspace: not closed, and
// past the approval of its plan. ready_to_merge is runnable: it waits for the
// merge to close.
func runnable(s core.WorkspaceState) bool {
	return s.Active() && s != core.WorkspaceRefining && s != core.WorkspaceAwaitingApproval
}

// Execute runs the workspaces at the same time and returns when all of them
// stopped: the error of one never stops the others. Results are ordered by
// milestone.
func (u RunActive) Execute(ctx context.Context, configDir string) ([]ActiveResult, error) {
	h := u.Host.fill()
	p, err := project(configDir)
	if err != nil {
		return nil, err
	}
	root, err := dataRoot(h.Env)
	if err != nil {
		return nil, err
	}
	all, err := scanWorkspaces(ctx, root)
	if err != nil {
		return nil, err
	}
	own, _, err := projectWorkspaces(h, p, configDir, all)
	if err != nil {
		return nil, err
	}
	var milestones []string
	for _, w := range own {
		if title, ok := p.Config.Branches.MilestoneTitle(w.Branch); ok && runnable(w.State) {
			milestones = append(milestones, title)
		}
	}
	slices.Sort(milestones)
	run := u.Run
	if run == nil {
		run = func(ctx context.Context, h Host, in RunWorkspaceInput) (core.WorkspaceState, error) {
			return RunWorkspace{Host: h, Version: u.Version}.Execute(ctx, in)
		}
	}
	out := make([]ActiveResult, len(milestones))
	var wg sync.WaitGroup
	for i, m := range milestones {
		wh := h
		wh.Log = h.Log.With("milestone", m)
		wg.Add(1)
		go func() {
			defer wg.Done()
			state, err := run(ctx, wh, RunWorkspaceInput{ConfigDir: configDir, Milestone: m})
			out[i] = ActiveResult{Milestone: m, State: state, Err: err}
		}()
	}
	wg.Wait()
	return out, nil
}

// Status reads the state of the workspace of a milestone (kluzo status).
type Status struct{ Host Host }

// ListWorkspaces lists the workspaces of the project on this machine
// (kluzo status without a milestone). Journals are read without migrating.
type ListWorkspaces struct{ Host Host }

// WorkspaceItem is a workspace in the list.
type WorkspaceItem struct {
	Milestone string         `json:"milestone"`
	State     string         `json:"state"`
	CostUSD   float64        `json:"cost_usd"`
	BudgetUSD float64        `json:"budget_usd,omitempty"`
	Nodes     map[string]int `json:"nodes"` // by node state
}

// Execute reads the workspaces of the project, ordered by milestone.
func (u ListWorkspaces) Execute(ctx context.Context, configDir string) ([]WorkspaceItem, error) {
	h := u.Host.fill()
	p, err := project(configDir)
	if err != nil {
		return nil, err
	}
	root, err := dataRoot(h.Env)
	if err != nil {
		return nil, err
	}
	all, err := scanWorkspaces(ctx, root)
	if err != nil {
		return nil, err
	}
	own, _, err := projectWorkspaces(h, p, configDir, all)
	if err != nil {
		return nil, err
	}
	out := []WorkspaceItem{}
	for _, w := range own {
		milestone, _ := p.Config.Branches.MilestoneTitle(w.Branch)
		err := readJournal(ctx, w, func(db *store.DB) error {
			snap, err := db.Snapshot(ctx)
			if err != nil {
				return err
			}
			st := status(milestone, snap)
			item := WorkspaceItem{Milestone: milestone, State: st.State, CostUSD: st.CostUSD, BudgetUSD: st.BudgetUSD, Nodes: map[string]int{}}
			for _, n := range st.Nodes {
				item.Nodes[n.State]++
			}
			out = append(out, item)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(out, func(a, b WorkspaceItem) int { return strings.Compare(a.Milestone, b.Milestone) })
	return out, nil
}

// StatusInput names the workspace.
type StatusInput struct{ ConfigDir, Milestone string }

// StatusNode is a node in the status.
type StatusNode struct {
	Issue   string `json:"issue"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Blocked string `json:"blocked_reason,omitempty"`
	// Detail is why the node is blocked, failed or cancelled, for a person.
	Detail   string  `json:"blocked_detail,omitempty"`
	Attempt  int     `json:"attempt"`
	Round    int     `json:"round"`
	CostUSD  float64 `json:"cost_usd"`
	MergeSHA string  `json:"merge_sha,omitempty"`
	// Areas are the areas the node declared; AreaDeviation the ones that
	// entered it by area.deviation, sorted, empty when there was none.
	Areas         []string `json:"areas"`
	AreaDeviation []string `json:"area_deviation"`
}

// StatusOutput is the state of a workspace, also the JSON of status --json.
type StatusOutput struct {
	Milestone string `json:"milestone"`
	Workspace string `json:"workspace"`
	State     string `json:"state"`
	// PauseReason is why a paused workspace is paused: budget, pause,
	// milestone_failed.
	PauseReason string `json:"pause_reason,omitempty"`
	Branch      string `json:"branch"`
	BranchOK    string `json:"milestone_branch"` // pending | done | failed
	// PlanSource is where the plan was read from when not from the checkout:
	// the ref, the commit and the hash of the file.
	PlanSource string       `json:"plan_source,omitempty"`
	PR         string       `json:"pr,omitempty"`
	CostUSD    float64      `json:"cost_usd"`
	BudgetUSD  float64      `json:"budget_usd,omitempty"`
	Nodes      []StatusNode `json:"nodes"`
	// Failed are the effects that gave up, for kluzo effect retry.
	Failed []StatusEffect `json:"failed_effects"`
	// Proposals are the pending proposals, for kluzo proposal approve|reject.
	Proposals []StatusProposal `json:"pending_proposals"`
	Disk      StatusDisk       `json:"disk"`
}

// StatusProposal is a pending proposal of the workspace.
type StatusProposal struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Issue    string `json:"issue"`
	Blocking bool   `json:"blocking"`
}

// StatusEffect is a failed effect of the outbox.
type StatusEffect struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	LastError string `json:"last_error"`
}

// StatusDisk is the disk the workspace uses (ADR 0025), in bytes: its
// directory, the download caches of the project, the images its gates built
// and the Docker build cache. Docker says why the last two are missing.
type StatusDisk struct {
	Workspace  int64  `json:"workspace"`
	Caches     int64  `json:"caches"`
	Images     int64  `json:"images"`
	BuildCache int64  `json:"build_cache"`
	Docker     string `json:"docker,omitempty"`
}

// Execute reads the projections of the workspace.
func (u Status) Execute(ctx context.Context, in StatusInput) (StatusOutput, error) {
	h := u.Host.fill()
	o, err := openWith(ctx, h, in.ConfigDir, in.Milestone, store.OpenReadOnly)
	if err != nil {
		return StatusOutput{}, err
	}
	defer func() { _ = o.db.Close() }()
	return fullStatus(ctx, h, o, in.Milestone)
}

// fullStatus is the status of an opened workspace, with its failed effects and
// its disk.
func fullStatus(ctx context.Context, h Host, o *opened, milestone string) (StatusOutput, error) {
	out := status(milestone, o.snap)
	created, err := o.created(ctx)
	if err != nil {
		return out, err
	}
	if created.PlanSource != nil {
		out.PlanSource = created.PlanSource.String()
	}
	failed, err := o.db.FailedEffects(ctx)
	if err != nil {
		return out, err
	}
	out.Failed = []StatusEffect{}
	for _, f := range failed {
		out.Failed = append(out.Failed, StatusEffect{ID: f.ID, Kind: f.Kind, LastError: f.LastError})
	}
	out.Proposals = []StatusProposal{}
	proposals, err := o.db.Proposals(ctx)
	if err != nil {
		return out, err
	}
	for _, p := range proposals {
		if p.State != contracts.ProposalPending {
			continue
		}
		sp := StatusProposal{ID: p.ID, Kind: p.Kind, Blocking: p.Blocking}
		if n, err := o.snap.Node(p.Node); err == nil {
			sp.Issue = n.IssueRef
		}
		out.Proposals = append(out.Proposals, sp)
	}
	out.Disk, err = disk(ctx, h, o)
	return out, err
}

// FollowInterval is how long kluzo status --follow waits between two looks at
// the journal.
const FollowInterval = time.Second

// FollowStatus is kluzo status --follow: it prints the status, then again at
// each new event of the journal, until the workspace is over or ctx ends.
type FollowStatus struct {
	Host Host
	// Wait blocks until it is time to look at the journal again and returns
	// the error of ctx when it ends (a timer of FollowInterval when nil).
	Wait func(ctx context.Context) error
}

// Execute calls emit with the status now and after each change of the journal.
// It returns nil when ctx ends (Ctrl-C) or when the workspace reaches a state that is
// not active (merged, archived, cancelled or failed).
func (u FollowStatus) Execute(ctx context.Context, in StatusInput, emit func(StatusOutput) error) error {
	h := u.Host.fill()
	wait := u.Wait
	if wait == nil {
		wait = func(ctx context.Context) error {
			t := time.NewTimer(FollowInterval)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	o, err := openWith(ctx, h, in.ConfigDir, in.Milestone, store.OpenReadOnly)
	if err != nil {
		return err
	}
	defer func() { _ = o.db.Close() }()
	var seen int64 // seq of the last event printed
	for {
		last, err := o.db.LastSeq(ctx)
		if err != nil {
			return ended(ctx, err)
		}
		if seen == 0 || last > seen {
			if o.snap, err = o.db.Snapshot(ctx); err != nil {
				return ended(ctx, err)
			}
			out, err := fullStatus(ctx, h, o, in.Milestone)
			if err != nil {
				return ended(ctx, err)
			}
			if err := emit(out); err != nil {
				return err
			}
			seen = last
			if !core.WorkspaceState(out.State).Active() {
				return nil
			}
		}
		if err := wait(ctx); err != nil {
			return ended(ctx, err)
		}
	}
}

// ended is nil when ctx ended (Ctrl-C), the error otherwise.
func ended(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// disk measures what the workspace takes on this machine.
func disk(ctx context.Context, h Host, o *opened) (StatusDisk, error) {
	var d StatusDisk
	var err error
	if d.Workspace, err = dirSize(o.place.Dir); err != nil {
		return d, err
	}
	if d.Caches, err = dirSize(o.place.Downloads); err != nil {
		return d, err
	}
	err = h.Docker.Probe(ctx)
	if err == nil {
		err = dockerDisk(ctx, h, o.snap.Workspace.ID, &d)
	}
	if err != nil {
		d.Docker = err.Error()
	}
	return d, nil
}

// dockerDisk adds the images of the compose projects of the workspace and
// the build cache.
func dockerDisk(ctx context.Context, h Host, workspace string, d *StatusDisk) error {
	images, err := h.Docker.Images(ctx)
	if err != nil {
		return err
	}
	for _, im := range images {
		if ws, _, ok := sessionenv.ParseComposeProject(im.Project); ok && ws == strings.ToLower(workspace) {
			d.Images += im.Size
		}
	}
	d.BuildCache, err = h.Docker.BuildCache(ctx)
	return err
}

func status(milestone string, s store.Snapshot) StatusOutput {
	w := s.Workspace
	out := StatusOutput{Milestone: milestone, Workspace: w.ID, State: string(w.State), PauseReason: string(w.PauseReason), Branch: w.Branch, BranchOK: string(w.Milestone),
		PR: w.PR.URL, CostUSD: config.USD(w.CostUSDMicros), BudgetUSD: config.USD(w.BudgetUSDMicros), Nodes: []StatusNode{}}
	for _, n := range s.Nodes {
		declared := slices.DeleteFunc(slices.Clone(n.Areas), func(a string) bool { return slices.Contains(n.AreaDeviation, a) })
		out.Nodes = append(out.Nodes, StatusNode{Areas: append([]string{}, declared...), AreaDeviation: append([]string{}, n.AreaDeviation...), Issue: n.IssueRef, Title: n.Title, State: string(n.State), Blocked: string(n.BlockedReason), Detail: n.BlockedDetail,
			Attempt: n.Attempt, Round: n.Round, CostUSD: config.USD(n.CostUSDMicros), MergeSHA: n.MergedSHA})
	}
	return out
}

// newOpenCode is the adapter of the OpenCode service, with the provider
// variables and the free-model policy of runtimes.opencode.
func newOpenCode(rt config.Runtime, env []string, home, logs string, clk clock.Clock) *opencode.Runtime {
	return opencode.New(opencode.Config{URL: rt.URL, MinVersion: rt.MinVersion, Home: home, LogDir: logs, ParentEnv: env,
		EnvAllow: rt.EnvAllow, ProviderEnv: rt.Env, FreeModels: rt.FreeModels, Clock: clk})
}
