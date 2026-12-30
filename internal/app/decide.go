package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/gitops"
	"github.com/kennyjsa/kluzo/internal/store"
	"github.com/kennyjsa/kluzo/internal/supervisor"
)

// The decisions of a person outside the plan (v0.1 item 10b): proposals
// (ADR 0020, without the web) and the exit of a blocked node, without the
// automatic triage of v0.2. They take no milestone: a proposal id and an
// issue name their workspace among those of the project on this machine. The
// person is an operator (--by, plan.md).

// journalsOf are the workspaces of the project on this machine whose
// journal was read. A journal of an older binary is migrated here, as kluzo
// run would: the decisions write to it anyway.
func journalsOf(ctx context.Context, h Host, p *config.Project, configDir string) ([]machineWorkspace, error) {
	root, err := dataRoot(h.Env)
	if err != nil {
		return nil, err
	}
	all, err := scanWorkspaces(ctx, root)
	if err != nil {
		return nil, err
	}
	own, unsure, err := projectWorkspaces(h, p, configDir, all)
	if err != nil {
		return nil, err
	}
	var older []machineWorkspace // of the project by name, at an older schema
	for _, w := range unsure {
		if errors.Is(w.Err, store.ErrSchema) && !errors.Is(w.Err, store.ErrFutureSchema) {
			w.Err = w.read(ctx, store.Open)
			older = append(older, w)
		}
	}
	migrated, _, err := projectWorkspaces(h, p, configDir, older)
	return append(own, migrated...), err
}

// readJournal runs fn on the journal of the workspace, opened read-only.
func readJournal(ctx context.Context, w machineWorkspace, fn func(*store.DB) error) error {
	db, err := store.OpenReadOnly(ctx, supervisor.Layout{Dir: w.Dir}.DB())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return fn(db)
}

// writeJournal runs fn on the journal of the workspace, opened to write.
func writeJournal(ctx context.Context, w machineWorkspace, fn func(*store.DB) error) error {
	db, err := store.Open(ctx, supervisor.Layout{Dir: w.Dir}.DB())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return fn(db)
}

// ListProposals lists the proposals of the workspaces of the project
// (kluzo proposal list).
type ListProposals struct{ Host Host }

// ProposalItem is a proposal in the list.
type ProposalItem struct {
	ID        string   `json:"id"`
	Milestone string   `json:"milestone"`
	Issue     string   `json:"issue"`
	Kind      string   `json:"kind"`
	State     string   `json:"state"`
	Changes   []string `json:"changes"` // the reasons, for a change
	// Rule and At are the rule and the path:line of the first change.
	Rule      string `json:"rule,omitempty"`
	At        string `json:"at,omitempty"`
	CreatedAt string `json:"created_at"`
	DecidedBy string `json:"decided_by,omitempty"`
}

// Execute reads the proposals, the pending ones first.
func (u ListProposals) Execute(ctx context.Context, configDir string) ([]ProposalItem, error) {
	h := u.Host.fill()
	p, err := project(configDir)
	if err != nil {
		return nil, err
	}
	ws, err := journalsOf(ctx, h, p, configDir)
	if err != nil {
		return nil, err
	}
	out := []ProposalItem{}
	for _, w := range ws {
		milestone, _ := p.Config.Branches.MilestoneTitle(w.Branch)
		err := readJournal(ctx, w, func(db *store.DB) error {
			ps, err := db.Proposals(ctx)
			if err != nil {
				return err
			}
			snap, err := db.Snapshot(ctx)
			if err != nil {
				return err
			}
			for _, pr := range ps {
				out = append(out, proposalItem(milestone, snap, pr))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(out, func(a, b ProposalItem) int {
		return boolOrder(a.State != contracts.ProposalPending, b.State != contracts.ProposalPending)
	})
	return out, nil
}

// proposalItem is a proposal of a workspace in the list.
func proposalItem(milestone string, snap store.Snapshot, pr store.ProposalRow) ProposalItem {
	item := ProposalItem{ID: pr.ID, Milestone: milestone, Kind: pr.Kind, State: pr.State, CreatedAt: pr.CreatedAt, DecidedBy: pr.DecidedBy, Changes: []string{}}
	if n, err := snap.Node(pr.Node); err == nil {
		item.Issue = n.IssueRef
	}
	var body core.ChangeProposal
	if json.Unmarshal(pr.Payload, &body) == nil {
		for _, c := range body.Changes {
			item.Changes = append(item.Changes, c.Reason)
		}
		if len(body.Changes) > 0 {
			item.Rule, item.At = body.Changes[0].Rule, body.Changes[0].Location()
		}
	}
	return item
}

// ShowProposal reads one proposal with what generated it (kluzo proposal
// show).
type ShowProposal struct{ Host Host }

// ShownChange is a change of a proposal: the rule, where it is and the lines
// around it at the head of the node, when the worktree is still there.
type ShownChange struct {
	Rule    string   `json:"rule,omitempty"`
	At      string   `json:"at"`
	Reason  string   `json:"reason"`
	Snippet []string `json:"snippet,omitempty"` // up to snippetLines lines around the line
}

// ShownProposal is a proposal in full.
type ShownProposal struct {
	ID        string        `json:"id"`
	Milestone string        `json:"milestone"`
	Issue     string        `json:"issue"`
	Title     string        `json:"title"`
	State     string        `json:"state"`
	DecidedBy string        `json:"decided_by,omitempty"`
	DecidedAt string        `json:"decided_at,omitempty"`
	Changes   []ShownChange `json:"changes"`
	// WorktreeCleaned is true when the worktree of the node is gone, so no
	// snippet could be read.
	WorktreeCleaned bool `json:"worktree_cleaned"`
}

// snippetLines is how many lines of a file a shown change carries.
const snippetLines = 5

// Execute reads the proposal from the workspace that has it.
func (u ShowProposal) Execute(ctx context.Context, configDir, id string) (ShownProposal, error) {
	h := u.Host.fill()
	p, err := project(configDir)
	if err != nil {
		return ShownProposal{}, err
	}
	ws, err := journalsOf(ctx, h, p, configDir)
	if err != nil {
		return ShownProposal{}, err
	}
	for _, w := range ws {
		var out ShownProposal
		var found bool
		err := readJournal(ctx, w, func(db *store.DB) error {
			ps, err := db.Proposals(ctx)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(ps, func(pr store.ProposalRow) bool { return pr.ID == id })
			if i < 0 {
				return nil
			}
			snap, err := db.Snapshot(ctx)
			if err != nil {
				return err
			}
			found, out = true, shownProposal(p, w, snap, ps[i])
			return nil
		})
		if err != nil || found {
			return out, err
		}
	}
	return ShownProposal{}, fmt.Errorf("%w has proposal %s", ErrNoWorkspace, id)
}

// shownProposal builds the proposal in full, reading the lines around each
// change from the worktree of its node.
func shownProposal(p *config.Project, w machineWorkspace, snap store.Snapshot, pr store.ProposalRow) ShownProposal {
	milestone, _ := p.Config.Branches.MilestoneTitle(w.Branch)
	out := ShownProposal{ID: pr.ID, Milestone: milestone, State: pr.State, DecidedBy: pr.DecidedBy, DecidedAt: pr.DecidedAt, Changes: []ShownChange{}}
	var tree string
	if n, err := snap.Node(pr.Node); err == nil {
		out.Issue, out.Title = n.IssueRef, n.Title
		tree = supervisor.Layout{Dir: w.Dir}.Worktree(n.IssueRef)
	}
	if _, err := os.Stat(tree); err != nil {
		out.WorktreeCleaned = true
	}
	var body core.ChangeProposal
	if json.Unmarshal(pr.Payload, &body) != nil {
		return out
	}
	for _, c := range body.Changes {
		sc := ShownChange{Rule: c.Rule, At: c.Location(), Reason: c.Reason}
		if !out.WorktreeCleaned && c.Line > 0 {
			sc.Snippet = linesAround(filepath.Join(tree, filepath.FromSlash(c.Path)), c.Line)
		}
		out.Changes = append(out.Changes, sc)
	}
	return out
}

// linesAround reads up to snippetLines lines of the file centered on line
// (1-based), each prefixed with its number; nil when the file or the line is
// not there.
func linesAround(path string, line int) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if line > len(lines) {
		return nil
	}
	from := max(line-snippetLines/2, 1)
	to := min(from+snippetLines-1, len(lines))
	from = max(to-snippetLines+1, 1)
	var out []string
	for n := from; n <= to; n++ {
		out = append(out, fmt.Sprintf("%d: %s", n, lines[n-1]))
	}
	return out
}

// boolOrder sorts false before true.
func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// DecideProposal approves or rejects a pending proposal
// (kluzo proposal approve|reject).
type DecideProposal struct{ Host Host }

// DecideProposalInput names the proposal and the decision.
type DecideProposalInput struct {
	ConfigDir string
	ID        string
	Approve   bool
	By        string // a login of tracker.operators; empty: the only operator
}

// Execute records the decision in the workspace of the proposal.
func (u DecideProposal) Execute(ctx context.Context, in DecideProposalInput) error {
	h := u.Host.fill()
	p, err := project(in.ConfigDir)
	if err != nil {
		return err
	}
	by, err := operator(p, in.By)
	if err != nil {
		return err
	}
	ws, err := journalsOf(ctx, h, p, in.ConfigDir)
	if err != nil {
		return err
	}
	for _, w := range ws {
		var has bool
		if err := readJournal(ctx, w, func(db *store.DB) error {
			ps, err := db.Proposals(ctx)
			has = slices.ContainsFunc(ps, func(pr store.ProposalRow) bool { return pr.ID == in.ID })
			return err
		}); err != nil {
			return err
		}
		if has {
			return writeJournal(ctx, w, func(db *store.DB) error {
				return supervisor.DecideProposal(ctx, db, h.IDs, h.Clock, p, in.ID, in.Approve, by)
			})
		}
	}
	return fmt.Errorf("%w has proposal %s", ErrNoWorkspace, in.ID)
}

// AnswerQuestion answers a question of an agent (kluzo answer): the answer
// goes to the session that asked, and takes the node out of blocked (question)
// when it waited for it.
type AnswerQuestion struct{ Host Host }

// AnswerQuestionInput names the question and the answer.
type AnswerQuestionInput struct {
	ConfigDir string
	ID        string
	Answer    string
	By        string // a login of tracker.operators; empty: the only operator
}

// Execute records the answer in the workspace of the question.
func (u AnswerQuestion) Execute(ctx context.Context, in AnswerQuestionInput) error {
	h := u.Host.fill()
	p, err := project(in.ConfigDir)
	if err != nil {
		return err
	}
	by, err := operator(p, in.By)
	if err != nil {
		return err
	}
	if strings.TrimSpace(in.Answer) == "" {
		return errors.New("the answer is empty")
	}
	ws, err := journalsOf(ctx, h, p, in.ConfigDir)
	if err != nil {
		return err
	}
	for _, w := range ws {
		var has bool
		if err := readJournal(ctx, w, func(db *store.DB) error {
			events, err := db.Events(ctx, 0, 0)
			if err != nil {
				return err
			}
			qs, err := store.Questions(events)
			has = slices.ContainsFunc(qs, func(q store.Question) bool { return q.QuestionID == in.ID })
			return err
		}); err != nil {
			return err
		}
		if has {
			return writeJournal(ctx, w, func(db *store.DB) error {
				return supervisor.DecideAnswer(ctx, db, h.IDs, h.Clock, p, in.ID, in.Answer, by)
			})
		}
	}
	return fmt.Errorf("%w has question %s", ErrNoWorkspace, in.ID)
}

// NodeAction is what a person does to a blocked node.
type NodeAction string

// The actions of kluzo node.
const (
	NodeRetry   NodeAction = "retry"
	NodeUnblock NodeAction = "unblock"
	NodeCancel  NodeAction = "cancel"
)

// DecideNode applies kluzo node retry|unblock|cancel to the node of an issue,
// in the active workspace of the project that has it.
type DecideNode struct{ Host Host }

// DecideNodeInput names the issue and the action.
type DecideNodeInput struct {
	ConfigDir string
	Issue     string
	Action    NodeAction
	By        string // a login of tracker.operators; empty: the only operator
}

// DecideNodeOutput is what the decision left: the branch a cancel published.
type DecideNodeOutput struct {
	Published string // "" when no branch was pushed
}

// Execute records the decision as an input of the core of the node. A cancel
// first pushes the branch of the node, when it has one, with the token of the
// bot: if the push fails the node keeps its state.
func (u DecideNode) Execute(ctx context.Context, in DecideNodeInput) (DecideNodeOutput, error) {
	var out DecideNodeOutput
	h := u.Host.fill()
	p, err := project(in.ConfigDir)
	if err != nil {
		return out, err
	}
	who, err := operator(p, in.By)
	if err != nil {
		return out, err
	}
	var input core.Input
	switch in.Action {
	case NodeRetry:
		input = core.Retry{By: who}
	case NodeUnblock:
		input = core.Unblock{By: who}
	case NodeCancel:
		input = core.Cancel{By: who}
	default:
		return out, fmt.Errorf("unknown node action %q", in.Action)
	}
	ws, err := journalsOf(ctx, h, p, in.ConfigDir)
	if err != nil {
		return out, err
	}
	var found []machineWorkspace
	for _, w := range ws {
		if _, ok := w.Nodes[in.Issue]; ok && w.active() {
			found = append(found, w)
		}
	}
	switch len(found) {
	case 0:
		return out, fmt.Errorf("%w is active with issue #%s", ErrNoWorkspace, in.Issue)
	case 1:
		err := writeJournal(ctx, found[0], func(db *store.DB) error {
			if in.Action == NodeCancel {
				branch, err := publishNode(ctx, h, p, in, db)
				if err != nil {
					return err
				}
				out.Published = branch
			}
			return supervisor.DecideNode(ctx, db, h.IDs, h.Clock, p, in.Issue, input)
		})
		if err != nil {
			out.Published = "" // the node was not cancelled
		}
		return out, err
	}
	return out, fmt.Errorf("issue #%s is in %d active workspaces", in.Issue, len(found))
}

// publishNode pushes the branch of the node to the remote with the token of
// the bot and returns it; a node that never had a branch publishes none.
func publishNode(ctx context.Context, h Host, p *config.Project, in DecideNodeInput, db *store.DB) (string, error) {
	branch, err := supervisor.BranchOfIssue(ctx, db, p, in.Issue)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(in.ConfigDir)
	if err != nil {
		return "", err
	}
	repo := filepath.Dir(abs)
	git := gitops.New(gitops.Config{ParentEnv: h.Env})
	has, err := git.HasBranch(ctx, repo, branch)
	if err != nil || !has {
		return "", err
	}
	integ, err := h.Connect(ctx, p, h.Env)
	if err != nil {
		return "", err
	}
	r, err := gitRemote(ctx, integ)
	if err != nil {
		return "", err
	}
	if err := git.Push(ctx, repo, r, "+refs/heads/"+branch+":refs/heads/"+branch); err != nil {
		return "", fmt.Errorf("push %s before the cancel: %w", branch, err)
	}
	return branch, nil
}

// RetryEffects returns failed effects to pending (kluzo effect retry, the
// exit after the cause is fixed): one by id, or every failed effect of the
// workspace of a milestone (--all <milestone>, Q69). It needs a green doctor.
type RetryEffects struct {
	Host Host
	// Doctor runs before the retry; nil means the Doctor of Host.
	Doctor func(ctx context.Context, configDir string) (DoctorOutput, error)
}

// RetryEffectsInput names the effect, or All with the milestone.
type RetryEffectsInput struct {
	ConfigDir string
	ID        string
	All       bool
	Milestone string // with All: the workspace whose failed effects return
	By        string // a login of tracker.operators; empty: the only operator
}

// ErrRetryUsage means effect retry names neither one effect nor --all with
// a milestone.
var ErrRetryUsage = errors.New("name one failed effect, or --all with a milestone")

// RetriedEffect is an effect returned to pending.
type RetriedEffect struct {
	ID, Kind, Milestone, LastError string
}

// Execute retries the effects, each workspace in one transaction.
func (u RetryEffects) Execute(ctx context.Context, in RetryEffectsInput) ([]RetriedEffect, error) {
	if in.All && (in.ID != "" || in.Milestone == "") || !in.All && (in.ID == "" || in.Milestone != "") {
		return nil, ErrRetryUsage
	}
	h := u.Host.fill()
	p, err := project(in.ConfigDir)
	if err != nil {
		return nil, err
	}
	by, err := operator(p, in.By)
	if err != nil {
		return nil, err
	}
	ws, err := journalsOf(ctx, h, p, in.ConfigDir)
	if err != nil {
		return nil, err
	}
	type batch struct {
		w   machineWorkspace
		ids []string
	}
	var batches []batch
	var out []RetriedEffect
	for _, w := range ws {
		milestone, _ := p.Config.Branches.MilestoneTitle(w.Branch)
		if !w.active() || in.All && milestone != in.Milestone {
			continue
		}
		b := batch{w: w}
		if err := readJournal(ctx, w, func(db *store.DB) error {
			failed, err := db.FailedEffects(ctx)
			for _, f := range failed {
				if in.All || f.ID == in.ID {
					b.ids = append(b.ids, f.ID)
					out = append(out, RetriedEffect{ID: f.ID, Kind: f.Kind, Milestone: milestone, LastError: f.LastError})
				}
			}
			return err
		}); err != nil {
			return nil, err
		}
		if len(b.ids) > 0 {
			batches = append(batches, b)
		}
	}
	if len(batches) == 0 {
		if in.All {
			return nil, fmt.Errorf("%w of %s is active with a failed effect", ErrNoWorkspace, in.Milestone)
		}
		return nil, fmt.Errorf("%w is active with the failed effect %s", ErrNoWorkspace, in.ID)
	}
	if err := requireDoctor(ctx, h, u.Doctor, in.ConfigDir, "retrying"); err != nil {
		return nil, err
	}
	for _, b := range batches {
		if err := writeJournal(ctx, b.w, func(db *store.DB) error {
			return supervisor.RetryEffects(ctx, db, h.IDs, h.Clock, b.ids, by)
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}
