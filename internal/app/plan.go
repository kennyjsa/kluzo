package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/gitops"
	"github.com/kennyjsa/kluzo/internal/platform/ids"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// ErrWorkspaceExists means the milestone already has a workspace here.
var ErrWorkspaceExists = errors.New("the milestone already has a workspace")

// PlanWorkspace creates the workspace of a milestone from its hand-written
// plan (kluzo plan, v0.1): the plan is checked against the project and the
// tracker, and the workspace waits for approval while the milestone branch
// is created or adopted.
type PlanWorkspace struct{ Host Host }

// PlanWorkspaceInput names the configuration and the milestone: its title,
// and its reference in the tracker (the number on GitHub) when the title is
// not enough to find it.
type PlanWorkspaceInput struct {
	ConfigDir string
	Milestone string // the title
	Ref       string // optional
	// PlanRef is a branch or a full commit id of the repository of the
	// tracker to read the plan file from, instead of the checkout; empty
	// reads the checkout.
	PlanRef string
}

// PlanWorkspaceOutput is the workspace created.
type PlanWorkspaceOutput struct {
	Milestone string // the title, which names the workspace
	Dir       string
	Nodes     int
	Warnings  []string // area label divergences and plan-only edges
}

// Execute checks the plan and creates the workspace. Problems of the plan
// wrap ErrInvalid.
func (u PlanWorkspace) Execute(ctx context.Context, in PlanWorkspaceInput) (PlanWorkspaceOutput, error) {
	h := u.Host.fill()
	p, err := project(in.ConfigDir)
	if err != nil {
		return PlanWorkspaceOutput{}, err
	}
	integ, err := h.Connect(ctx, p, h.Env)
	if err != nil {
		return PlanWorkspaceOutput{}, err
	}
	ref, err := milestoneRef(ctx, integ.Tracker, in.Milestone, in.Ref)
	if err != nil {
		return PlanWorkspaceOutput{}, err
	}
	pl, err := place(h.Env, p, in.ConfigDir, in.Milestone)
	if err != nil {
		return PlanWorkspaceOutput{}, err
	}
	var text planText
	if in.PlanRef != "" {
		if text, err = readPlanRef(ctx, h, pl, integ, in.PlanRef); err != nil {
			return PlanWorkspaceOutput{}, err
		}
	}
	g, err := checkedGraph(ctx, integ, in.ConfigDir, ref, text)
	if err != nil {
		return PlanWorkspaceOutput{}, err
	}
	if err := checkTag(ctx, h, g.Plan, integ); err != nil {
		return PlanWorkspaceOutput{}, err
	}
	if _, err := os.Stat(pl.DB()); err == nil {
		return PlanWorkspaceOutput{}, fmt.Errorf("%w: %s", ErrWorkspaceExists, pl.Dir)
	}
	// The base is main on the remote, where the milestone branch is created
	// from: the local main may be behind it. With base: in the plan it is the
	// head of the branch of that milestone, once its workspace is ready.
	baseBranch := p.Config.Branches.MainBranch()
	if g.Plan.Base != "" {
		if err := checkBaseWorkspace(ctx, h, in.ConfigDir, g.Plan); err != nil {
			return PlanWorkspaceOutput{}, err
		}
		baseBranch = p.Config.Branches.MilestoneBranch(g.Plan.Base)
	}
	base, err := integ.SCM.BranchHead(ctx, baseBranch)
	if err != nil {
		return PlanWorkspaceOutput{}, fmt.Errorf("read the head of %s on the remote: %w", baseBranch, err)
	}
	if err := checkReferences(ctx, h, p, pl, integ, baseBranch, base); err != nil {
		return PlanWorkspaceOutput{}, err
	}
	frozen, err := freezeContext(ctx, h, p, pl)
	if err != nil {
		return PlanWorkspaceOutput{}, err
	}
	now := h.Clock.Now()
	wsID, err := h.IDs.New(ids.Workspace, now)
	if err != nil {
		return PlanWorkspaceOutput{}, err
	}
	budget := g.Plan.Budget.USD
	if budget == 0 {
		budget = p.Config.Budgets.Milestone.USD
	}
	w := supervisor.NewWorkspace{
		Created: contracts.WorkspaceCreated{ID: wsID, Branch: p.Config.Branches.MilestoneBranch(g.Plan.Milestone), BaseSHA: base, Base: g.Plan.Base, Profile: g.Plan.Profile, BudgetUSDMicros: config.USDMicros(budget), NodeTargetUSDMicros: config.USDMicros(g.Plan.Budget.NodeTargetUSD), MilestoneRef: ref, PlanSource: text.source},
		Edges:   g.Graph.Edges,
		Context: frozen,
	}
	for _, n := range g.Plan.Nodes {
		ref := strconv.Itoa(n.Issue)
		if _, ok := g.Graph.Nodes[ref]; !ok || n.Excluded {
			continue
		}
		id, err := h.IDs.New(ids.Node, now)
		if err != nil {
			return PlanWorkspaceOutput{}, err
		}
		b := p.Config.Budgets.Node
		if n.Budget.Attempts > 0 {
			b.Attempts = n.Budget.Attempts
		}
		if n.Budget.Minutes > 0 {
			b.Minutes = n.Budget.Minutes
		}
		if n.Budget.USD > 0 {
			b.USD = n.Budget.USD
		}
		w.Nodes = append(w.Nodes, supervisor.NewNode{ID: id, Added: contracts.NodeAdded{IssueRef: ref, Title: n.Title, Areas: g.Graph.Nodes[ref].Areas,
			Budget: contracts.NodeBudget{Attempts: b.Attempts, Minutes: b.Minutes, USDMicros: config.USDMicros(b.USD)}}})
	}
	if text.source != nil {
		// The approval and the run read this copy, whatever the ref does later.
		if err := os.MkdirAll(pl.Dir, 0o755); err != nil {
			return PlanWorkspaceOutput{}, err
		}
		if err := os.WriteFile(pl.PlanCopy(), text.data, 0o644); err != nil {
			return PlanWorkspaceOutput{}, err
		}
	}
	db, err := store.Open(ctx, pl.DB())
	if err != nil {
		return PlanWorkspaceOutput{}, err
	}
	defer func() { _ = db.Close() }()
	if err := supervisor.CreateWorkspace(ctx, db, h.IDs, h.Clock, w); err != nil {
		return PlanWorkspaceOutput{}, err
	}
	return PlanWorkspaceOutput{Milestone: g.Plan.Milestone, Dir: pl.Dir, Nodes: len(w.Nodes), Warnings: g.Warnings}, nil
}

// checkTag checks the tag of the plan, when it has one: a valid git tag name
// that the remote of the tracker does not have yet. Problems wrap ErrInvalid.
func checkTag(ctx context.Context, h Host, plan *config.Plan, integ Integrations) error {
	if plan.Tag == "" {
		return nil
	}
	git := gitops.New(gitops.Config{ParentEnv: h.Env})
	if err := git.CheckTagName(ctx, plan.Tag); err != nil {
		return fmt.Errorf("%w: %s: tag: %w", ErrInvalid, plan.File(), err)
	}
	r, err := gitRemote(ctx, integ)
	if err != nil {
		return err
	}
	_, exists, err := git.RemoteTag(ctx, r, plan.Tag)
	if err != nil {
		return fmt.Errorf("look for the tag %s on the remote: %w", plan.Tag, err)
	}
	if exists {
		return fmt.Errorf("%w: %s: tag %q already exists on the remote", ErrInvalid, plan.File(), plan.Tag)
	}
	return nil
}

// checkBaseWorkspace checks that the milestone the plan starts from has a
// workspace here that is ready to merge or merged; problems wrap ErrInvalid.
func checkBaseWorkspace(ctx context.Context, h Host, configDir string, plan *config.Plan) error {
	o, err := openWith(ctx, h, configDir, plan.Base, store.OpenReadOnly)
	if errors.Is(err, ErrNoWorkspace) {
		return fmt.Errorf("%w: %s: base: milestone %q has no workspace on this machine", ErrInvalid, plan.File(), plan.Base)
	}
	if err != nil {
		return err
	}
	defer func() { _ = o.db.Close() }()
	switch s := o.snap.Workspace.State; s {
	case core.WorkspaceReadyToMerge, core.WorkspaceMerged:
		return nil
	default:
		return fmt.Errorf("%w: %s: base: the workspace of %q is %s, not %s or %s", ErrInvalid, plan.File(), plan.Base, s, core.WorkspaceReadyToMerge, core.WorkspaceMerged)
	}
}

// checkReferences checks that each reference of kluzo.yaml and of the roles
// matches something in the base commit; the shape was checked on load. Without
// references the repository is not touched.
func checkReferences(ctx context.Context, h Host, p *config.Project, pl Place, integ Integrations, branch, base string) error {
	if len(p.Config.References) == 0 && !slices.ContainsFunc(slices.Collect(maps.Values(p.Roles)), func(r *config.Role) bool { return len(r.References) > 0 }) {
		return nil
	}
	list := h.BaseFiles
	if list == nil {
		list = func(ctx context.Context, repo, branch, commit string, integ Integrations) ([]string, error) {
			return baseFiles(ctx, h.Env, repo, branch, commit, integ)
		}
	}
	files, err := list(ctx, pl.Repo, branch, base, integ)
	if err != nil {
		return fmt.Errorf("list the files of the base commit %s: %w", base, err)
	}
	if errs := p.CheckReferences(files); len(errs) > 0 {
		return fmt.Errorf("%w:\n%w", ErrInvalid, errs)
	}
	return nil
}

// baseFiles reads the tree of the commit from the repository, fetching the
// commit with the token of the bot when only the remote has it.
func baseFiles(ctx context.Context, env []string, repo, branch, commit string, integ Integrations) ([]string, error) {
	r, err := gitRemote(ctx, integ)
	if err != nil {
		return nil, err
	}
	return gitops.New(gitops.Config{ParentEnv: env}).FilesAt(ctx, repo, r, branch, commit)
}

// gitRemote is the remote of the tracker with the token of the bot.
func gitRemote(ctx context.Context, integ Integrations) (gitops.Remote, error) {
	r := gitops.Remote{URL: integ.Remote}
	if integ.GitToken != nil {
		tok, err := integ.GitToken(ctx)
		if err != nil {
			return r, err
		}
		r.Token = tok
	}
	return r, nil
}

// planText is a plan read from a git ref (kluzo plan --plan-ref); the zero
// value means the checkout.
type planText struct {
	data   []byte
	file   string // names the plan in the errors: <ref>:<path>
	source *contracts.PlanSource
}

// planRepoPath is the path of the plan file in the repository.
func planRepoPath(pl Place) (string, error) {
	rel, err := filepath.Rel(pl.Repo, config.PlanPath(pl.ConfigDir, pl.Milestone))
	return filepath.ToSlash(rel), err
}

// readPlanRef reads the plan file of the milestone from ref, fetched from the
// remote of the tracker by the git of Kluzo. A ref or a file that is not there
// wraps ErrInvalid.
func readPlanRef(ctx context.Context, h Host, pl Place, integ Integrations, ref string) (planText, error) {
	if err := config.CheckPlanName(pl.ConfigDir, pl.Milestone); err != nil {
		return planText{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	path, err := planRepoPath(pl)
	if err != nil {
		return planText{}, err
	}
	r, err := gitRemote(ctx, integ)
	if err != nil {
		return planText{}, err
	}
	sha, data, err := gitops.New(gitops.Config{ParentEnv: h.Env}).ReadFileAt(ctx, pl.Repo, r, ref, path)
	if err != nil {
		return planText{}, fmt.Errorf("%w: cannot read the plan from ref %q of %s: %w", ErrInvalid, ref, integ.Remote, err)
	}
	sum := sha256.Sum256(data)
	return planText{data: data, file: ref + ":" + path, source: &contracts.PlanSource{Ref: ref, SHA: sha, Hash: hex.EncodeToString(sum[:])}}, nil
}

// planCopy returns the plan the workspace was created from when it came from
// a ref: the copy kept in the workspace, checked against the hash in the
// journal. A workspace created from the checkout gives the zero value.
func planCopy(pl Place, c contracts.WorkspaceCreated) (planText, error) {
	if c.PlanSource == nil {
		return planText{}, nil
	}
	data, err := os.ReadFile(pl.PlanCopy())
	if err != nil {
		return planText{}, err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != c.PlanSource.Hash {
		return planText{}, fmt.Errorf("%w: %s does not match the hash of the plan read from %s; run kluzo plan again", ErrInvalid, pl.PlanCopy(), c.PlanSource.Ref)
	}
	path, err := planRepoPath(pl)
	if err != nil {
		return planText{}, err
	}
	return planText{data: data, file: c.PlanSource.Ref + ":" + path, source: c.PlanSource}, nil
}

// milestoneRef finds the milestone titled title in the tracker. Without ref,
// exactly one milestone must have the title; with it, the milestone ref must
// have the title. Anything else is a configuration error (interfaces.md).
func milestoneRef(ctx context.Context, tr ports.Tracker, title, ref string) (string, error) {
	if ref != "" {
		m, err := tr.Milestone(ctx, ref)
		switch {
		case errors.Is(err, ports.ErrNotFound), errors.Is(err, ports.ErrInvalid):
			return "", fmt.Errorf("%w: milestone %s is not in the tracker: %w", ErrInvalid, ref, err)
		case err != nil:
			return "", err
		case m.Title != title:
			return "", fmt.Errorf("%w: milestone %s is titled %q, not %q", ErrInvalid, ref, m.Title, title)
		}
		return ref, nil
	}
	ms, err := tr.MilestonesByTitle(ctx, title)
	if err != nil {
		return "", err
	}
	switch len(ms) {
	case 0:
		return "", fmt.Errorf("%w: no milestone titled %q in the tracker", ErrInvalid, title)
	case 1:
		return ms[0].Ref, nil
	}
	refs := make([]string, len(ms))
	for i, m := range ms {
		refs[i] = m.Ref
	}
	return "", fmt.Errorf("%w: %d milestones are titled %q (%s): choose one with --ref", ErrInvalid, len(ms), title, strings.Join(refs, ", "))
}

// checkedGraph loads the plan and its graph; problems wrap ErrInvalid.
func checkedGraph(ctx context.Context, integ Integrations, configDir, ref string, text planText) (LoadGraphOutput, error) {
	g, err := LoadGraph{Tracker: integ.Tracker}.Execute(ctx, LoadGraphInput{ConfigDir: configDir, MilestoneRef: ref, PlanData: text.data, PlanFile: text.file})
	if err != nil {
		return g, err
	}
	if len(g.Problems) > 0 {
		return g, fmt.Errorf("%w:\n%w", ErrInvalid, config.Errors(g.Problems))
	}
	return g, nil
}

// ApprovePlan approves the plan of a workspace awaiting approval (kluzo
// approve): the plan is checked again, and its commit on the milestone
// branch goes to the outbox with the move to approved.
type ApprovePlan struct{ Host Host }

// ApprovePlanInput names the workspace (the milestone title) and who
// approves.
type ApprovePlanInput struct {
	ConfigDir string
	Milestone string
	By        string // a login of tracker.operators; empty: the only operator
}

// Execute approves the plan.
func (u ApprovePlan) Execute(ctx context.Context, in ApprovePlanInput) error {
	h := u.Host.fill()
	o, err := open(ctx, h, in.ConfigDir, in.Milestone)
	if err != nil {
		return err
	}
	defer func() { _ = o.db.Close() }()
	if s := o.snap.Workspace.State; s != core.WorkspaceAwaitingApproval {
		return fmt.Errorf("the workspace is %s, not awaiting approval", s)
	}
	by, err := operator(o.project, in.By)
	if err != nil {
		return err
	}
	integ, err := h.Connect(ctx, o.project, h.Env)
	if err != nil {
		return err
	}
	created, err := o.created(ctx)
	if err != nil {
		return err
	}
	// A plan read from a ref is approved as recorded, not as the ref is now.
	text, err := planCopy(o.place, created)
	if err != nil {
		return err
	}
	g, err := checkedGraph(ctx, integ, in.ConfigDir, created.MilestoneRef, text)
	if err != nil {
		return err
	}
	content := text.data
	if text.source == nil {
		if content, err = os.ReadFile(config.PlanPath(o.place.ConfigDir, in.Milestone)); err != nil {
			return err
		}
	}
	rel, err := planRepoPath(o.place)
	if err != nil {
		return err
	}
	return supervisor.ApprovePlan(ctx, o.db, h.IDs, h.Clock, supervisor.PlanApproval{
		Approved: contracts.PlanApproved{PlanVersion: g.Plan.PlanVersion, CreatedIssues: []int{}, By: by},
		Path:     rel, Content: content, SyncDependencies: g.PlanOnly,
	})
}
