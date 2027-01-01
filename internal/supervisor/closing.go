package supervisor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/gitops"
	"github.com/kennyjsa/kluzo/internal/platform/glob"
	"github.com/kennyjsa/kluzo/internal/platform/redact"
	"github.com/kennyjsa/kluzo/internal/platform/text"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/store"
)

// The milestone branch and the closing (ADR 0003, F22 in v0.1): the branch is
// created or adopted when the workspace is created; with every node
// integrated, the PR milestone → main is opened and the workspace is ready to
// merge; the merge on main is human, and Kluzo only observes it.

// defaultPollInterval is how often the merge on main is observed when
// tracker.poll_interval is not set.
const defaultPollInterval = 30 * time.Second

// mainBranch is the main branch of the project.
func (s *Supervisor) mainBranch() string { return s.cfg.Project.Config.Branches.MainBranch() }

// transitionWorkspace moves the workspace in t with the effects of the move;
// mergeSHA is the merge commit on main, for the move to merged.
func (s *Supervisor) transitionWorkspace(t *store.Tx, trigger core.WorkspaceTrigger, h store.Header, mergeSHA string) error {
	from, err := t.WorkspaceState()
	if err != nil {
		return err
	}
	to, err := core.NextWorkspace(from, trigger)
	if err != nil {
		return fmt.Errorf("workspace: %w", err)
	}
	m, err := t.MilestoneState()
	if err != nil {
		return err
	}
	slots, err := t.NodeSlots()
	if err != nil {
		return err
	}
	nodes := nodeStates(slots, func(n store.NodeSlot) core.NodeState { return n.State })
	specs, err := s.effectSpecs(h, "", "", core.WorkspaceEffects(core.WorkspaceMove{From: from, To: to, Trigger: trigger, Milestone: m, Nodes: nodes,
		Tag: s.cfg.Tag, TagMessage: s.cfg.TagMessage, MergeSHA: mergeSHA}))
	if err != nil {
		return err
	}
	_, err = t.TransitionWorkspace(trigger, h, specs...)
	return err
}

// moveWorkspace applies a workspace trigger in its own transaction.
func (s *Supervisor) moveWorkspace(ctx context.Context, trigger core.WorkspaceTrigger) error {
	h, err := s.header()
	if err != nil {
		return err
	}
	return s.d.DB.Tx(ctx, func(t *store.Tx) error { return s.transitionWorkspace(t, trigger, h, "") })
}

// ensureMilestone creates or adopts the milestone branch, locally and on the
// remote: a branch on the remote is adopted (fetched, or the local one
// fast-forwarded); a branch only local is pushed; a branch on neither side is
// created on the remote from main, or from the head of the base milestone the
// workspace started from, through the SCM, and fetched.
func (s *Supervisor) ensureMilestone(ctx context.Context) error {
	b := s.cfg.Branch
	_, err := s.d.SCM.BranchHead(ctx, b)
	switch {
	case errors.Is(err, ports.ErrNotFound):
		local, err := s.d.Git.HasBranch(ctx, s.cfg.Repo, b)
		if err != nil {
			return err
		}
		if !local {
			from, err := s.branchOrigin(ctx)
			if err != nil {
				return err
			}
			if _, err := s.d.SCM.EnsureBranch(ctx, b, from); err != nil {
				return err
			}
		}
	case err != nil:
		return err
	}
	if _, err := s.syncMilestone(ctx); err != nil {
		return err
	}
	return s.push(ctx, branchRef(b)+":"+branchRef(b))
}

// branchOrigin is what the milestone branch is created from: main, or the
// commit that was the head of the base milestone when kluzo plan ran.
func (s *Supervisor) branchOrigin(ctx context.Context) (string, error) {
	c, err := s.d.DB.Created(ctx)
	if err != nil {
		return "", err
	}
	if c.Base != "" {
		return c.BaseSHA, nil
	}
	return s.mainBranch(), nil
}

// closeMilestone runs tracker.close_milestone: the milestone of the tracker
// the workspace delivered is closed, which is a success when it already is.
func (s *Supervisor) closeMilestone(ctx context.Context) error {
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil {
		return err
	}
	ref := snap.Workspace.MilestoneRef
	if ref == "" {
		return fmt.Errorf("workspace has no tracker milestone ref: %w", ports.ErrPermanent)
	}
	return s.d.Tracker.CloseMilestone(ctx, ref)
}

// tagMilestone runs git.tag_milestone: the annotated tag of the plan (the name
// in Title, the message in Body) goes on the merge commit of the milestone on
// main (Ref) and to the remote, with milestone.tagged in the transaction that
// completes the effect. A tag already at that commit counts as done; one at
// another commit is a permanent error, which notifies, and is never moved.
func (s *Supervisor) tagMilestone(ctx context.Context, f store.Effect, p effectPayload) error {
	tag, sha := p.Do.Title, p.Do.Ref
	if sha == "" {
		return fmt.Errorf("the PR has no merge commit to tag %s: %w", tag, ports.ErrPermanent)
	}
	r, err := s.remote(ctx)
	if err != nil {
		return err
	}
	if err := s.d.Git.PushTag(ctx, s.cfg.Repo, r, tag, p.Do.Body, sha); err != nil {
		return err
	}
	h, err := s.header()
	if err != nil {
		return err
	}
	body, _ := json.Marshal(contracts.MilestoneTagged{Tag: tag, SHA: sha}) // plain data
	return s.d.DB.Tx(ctx, func(t *store.Tx) error {
		if _, err := t.Append(store.Event{Header: h, Kind: contracts.EventMilestoneTagged, Payload: body}); err != nil {
			return err
		}
		return completed(f)(t, h.TS)
	})
}

// openPR runs the closing of v0.1: the PR milestone → main with a simple body
// (no E2E and no report yet), pr.opened, the workspace ready to merge and a
// notification, in one transaction with the completion of the effect.
func (s *Supervisor) openPR(ctx context.Context, f store.Effect) error {
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil {
		return err
	}
	if snap.Workspace.State != core.WorkspaceClosing {
		return s.d.DB.Tx(ctx, func(t *store.Tx) error { return completed(f)(t, s.d.Clock.Now()) })
	}
	b := s.cfg.Branch
	if _, err := s.syncMilestone(ctx); err != nil {
		return err
	}
	if err := s.push(ctx, branchRef(b)+":"+branchRef(b)); err != nil {
		return err
	}
	created, err := s.d.DB.Created(ctx)
	if err != nil {
		return err
	}
	body, err := prBody(s.cfg.Milestone, snap.Nodes, created.PlanSource)
	if err != nil {
		return err
	}
	events, err := s.d.DB.Events(ctx, 0, 0)
	if err != nil {
		return err
	}
	syncs, err := store.MilestoneSyncs(events)
	if err != nil {
		return err
	}
	body = syncsSection(body, syncs)
	control, err := s.controlChanges(ctx, snap.Nodes)
	if err != nil {
		return err
	}
	body = controlSection(body, control)
	tests, err := s.milestoneTests(ctx)
	if err != nil {
		return err
	}
	body = testsSection(body, tests)
	pr, err := s.d.SCM.OpenPR(ctx, ports.NewPR{Title: "Milestone " + s.cfg.Milestone, Body: body, Head: b, Base: s.mainBranch()}, f.IdemKey)
	if err != nil {
		return err
	}
	h, err := s.header()
	if err != nil {
		return err
	}
	opened, _ := json.Marshal(contracts.PROpened{Ref: pr.Ref, URL: pr.URL}) // plain data
	notify, err := s.effectSpecs(h, "", "", []core.Effect{{Kind: core.EffectNotify, Key: "notify", Title: "Milestone " + s.cfg.Milestone + " ready to merge",
		Body: "PR " + pr.URL + ": review it and merge it into " + s.mainBranch() + "; the merge is yours.", Priority: ports.PriorityHigh}})
	if err != nil {
		return err
	}
	return s.d.DB.Tx(ctx, func(t *store.Tx) error {
		if _, err := t.Append(store.Event{Header: h, Kind: contracts.EventPROpened, Payload: opened}, notify...); err != nil {
			return err
		}
		th, err := s.header()
		if err != nil {
			return err
		}
		if err := s.transitionWorkspace(t, core.TriggerClosingDone, th, ""); err != nil {
			return err
		}
		return completed(f)(t, th.TS)
	})
}

// prBody is the description of the PR milestone → main in v0.1: the nodes
// integrated, each with the closing word the tracker acts on at the human
// merge, the nodes not delivered (cancelled) with why and without it, and that
// the merge is human. A node whose integrated attempt replaced tests (ADR 0027)
// adds the section Tests replaced.
func prBody(milestone string, nodes []store.NodeRow, plan *contracts.PlanSource) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Milestone %s, delivered by Kluzo.\n\n", milestone)
	if plan != nil {
		fmt.Fprintf(&b, "Plan read from %s.\n\n", plan)
	}
	var cancelled []store.NodeRow
	for _, n := range nodes {
		switch n.State {
		case core.NodeIntegrated:
			fmt.Fprintf(&b, "- Closes #%s %s (merge %s)\n", n.IssueRef, n.Title, short(n.MergedSHA))
		case core.NodeCancelled:
			cancelled = append(cancelled, n)
		}
	}
	if len(cancelled) > 0 {
		b.WriteString("\n### Not delivered\n\n")
	}
	for _, n := range cancelled {
		fmt.Fprintf(&b, "- #%s %s: %s\n", n.IssueRef, n.Title, cmp.Or(n.BlockedDetail, "cancelled"))
	}
	replaced, err := testsReplaced(nodes)
	if err != nil {
		return "", err
	}
	if replaced != "" {
		b.WriteString("\n### Tests replaced\n\nThese tests were replaced without a human (ADR 0027); check that the new ones cover what the old ones covered.\n\n```\n" + replaced + "```\n")
	}
	b.WriteString("\nThe merge into the main branch is yours. A merge commit keeps each node revertible (ADR 0009).\n")
	return b.String(), nil
}

// syncsSection adds the section Synced with main to
// the PR body when main entered the milestone while it ran (ADR 0003).
func syncsSection(body string, syncs []contracts.MilestoneSynced) string {
	if len(syncs) == 0 {
		return body
	}
	var b strings.Builder
	b.WriteString("\n### Synced with main\n\nThese commits of the main branch entered the milestone between integrations, each followed by the gates.\n\n")
	for _, s := range syncs {
		b.WriteString("- " + s.Line() + "\n")
	}
	return body + b.String()
}

// testCounts is what the milestone diff did to the tests, only counted and
// never classified (ADR 0031): the _test.go files removed and the Skip,
// SkipNow and Skipf calls added.
type testCounts struct {
	Removed, Skips int
}

var skipCall = regexp.MustCompile(`\.Skip(Now|f)?\(`)

// countTests counts, in the files of a diff, the removed _test.go files and
// the added lines of _test.go files that call Skip, SkipNow or Skipf.
func countTests(files []gitops.DiffFile) testCounts {
	var c testCounts
	for _, f := range files {
		if !strings.HasSuffix(f.Path, "_test.go") {
			continue
		}
		if f.Deleted {
			c.Removed++
		}
		for _, l := range f.AddedText {
			if skipCall.MatchString(l.Text) {
				c.Skips++
			}
		}
	}
	return c
}

// milestoneTests counts the test changes of the whole milestone against main:
// what the PR milestone → main would merge, whatever guard.tests says.
func (s *Supervisor) milestoneTests(ctx context.Context) (testCounts, error) {
	r, err := s.remote(ctx)
	if err != nil {
		return testCounts{}, err
	}
	m, err := s.d.Git.MergeMain(ctx, s.cfg.Repo, r, s.mainBranch(), s.cfg.Branch)
	if err != nil {
		return testCounts{}, err
	}
	files, err := s.d.Git.Diff(ctx, s.cfg.Repo, m.Main, cmp.Or(m.Commit, m.Tip))
	if err != nil {
		return testCounts{}, err
	}
	return countTests(files), nil
}

// testsSection adds to the PR body the line with the counts of the test
// changes of the milestone.
func testsSection(body string, c testCounts) string {
	return fmt.Sprintf("%s\nTest changes in the milestone: %d _test.go files removed, %d Skip/SkipNow/Skipf calls added.\n", body, c.Removed, c.Skips)
}

// controlChange is a file of the control code (control_paths) and the issues
// of the integrated nodes that changed it.
type controlChange struct {
	Path  string
	Nodes []string
}

// controlChanges lists the files matching control_paths that the integrated
// nodes changed in their merges, in path order. Nothing is listed when
// control_paths is empty.
func (s *Supervisor) controlChanges(ctx context.Context, nodes []store.NodeRow) ([]controlChange, error) {
	globs := s.cfg.Project.Config.ControlPaths
	if len(globs) == 0 {
		return nil, nil
	}
	by := map[string][]string{}
	for _, n := range nodes {
		if n.State != core.NodeIntegrated || n.MergedSHA == "" {
			continue
		}
		files, err := s.d.Git.Diff(ctx, s.cfg.Repo, n.MergedSHA+"^1", n.MergedSHA)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if slices.ContainsFunc(globs, func(g string) bool { return glob.Match(g, f.Path) }) {
				by[f.Path] = append(by[f.Path], n.IssueRef)
			}
		}
	}
	out := make([]controlChange, 0, len(by))
	for path, refs := range by {
		out = append(out, controlChange{Path: path, Nodes: refs})
	}
	slices.SortFunc(out, func(a, b controlChange) int { return cmp.Compare(a.Path, b.Path) })
	return out, nil
}

// controlSection adds the section Control code changed to the PR body: each
// file with the nodes that changed it, or that nothing changed.
func controlSection(body string, changes []controlChange) string {
	var b strings.Builder
	b.WriteString("\n### Control code changed\n\n")
	if len(changes) == 0 {
		b.WriteString("No control code changed.\n")
		return body + b.String()
	}
	b.WriteString("Review these files with care: they enforce the rules the agents work under.\n\n")
	for _, c := range changes {
		refs := make([]string, len(c.Nodes))
		for i, n := range c.Nodes {
			refs[i] = "#" + n
		}
		fmt.Fprintf(&b, "- %s (%s)\n", c.Path, strings.Join(refs, ", "))
	}
	return body + b.String()
}

// prReplacedLines is how many files the section Tests replaced lists.
const prReplacedLines = 50

// testsReplaced lists, one line per file, the tests replaced by the integrated
// attempt of each integrated node: `#<issue> <file>: -<removed> +<added>`. The
// lines are redacted and cut. The result is empty when nothing was replaced.
func testsReplaced(nodes []store.NodeRow) (string, error) {
	redactor := redact.New()
	var lines []string
	for _, n := range nodes {
		if n.State != core.NodeIntegrated {
			continue
		}
		r, err := run(n)
		if err != nil {
			return "", err
		}
		for _, f := range r.Replaced {
			l := fmt.Sprintf("#%s %s: -%d +%d", n.IssueRef, f.Path, len(f.Removed), len(f.Added))
			lines = append(lines, text.Clip(redactor.String(l), lineMax, text.Ellipsis))
		}
	}
	if len(lines) > prReplacedLines {
		lines = append(lines[:prReplacedLines], fmt.Sprintf("+%d files omitted", len(lines)-prReplacedLines))
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func short(sha string) string { return sha[:min(len(sha), 12)] }

// watchMerge observes, at most once per poll interval, whether the PR
// milestone → main was merged, and then moves the workspace to merged. A
// failure to ask is logged and asked again at the next interval.
func (s *Supervisor) watchMerge(ctx context.Context, w *store.WorkspaceRow) (bool, error) {
	now := s.d.Clock.Now()
	if w.PR.Ref == "" || (!s.polled.IsZero() && now.Sub(s.polled) < s.pollInterval()) {
		return false, nil
	}
	s.polled = now
	pr, err := s.d.SCM.PR(ctx, w.PR.Ref)
	if err != nil {
		s.d.Log.Warn("could not read the PR milestone → main", "pr", w.PR.Ref, "err", err)
		return false, nil
	}
	if !pr.Merged {
		return false, nil
	}
	h, err := s.header()
	if err != nil {
		return false, err
	}
	return true, s.d.DB.Tx(ctx, func(t *store.Tx) error { return s.transitionWorkspace(t, core.TriggerMergedToMain, h, pr.MergeSHA) })
}
