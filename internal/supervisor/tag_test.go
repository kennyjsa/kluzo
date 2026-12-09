package supervisor_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
)

// taggedEnv runs the workspace of the plan with a tag up to the PR, leaves a
// node branch on the remote, and has the human merge: main gets a merge
// commit, whose id it returns. before runs on the env just before the merge.
func taggedEnv(t *testing.T, tag string, before func(e *env, merge string)) (*env, string) {
	t.Helper()
	e := newEnvWith(t, envOpts{tag: tag, tagMessage: "Slice release"}, impl(implemented()), rev(reviewed(true, nil)))
	e.pushNodeBranch()
	e.drain()
	snap, err := e.db.Snapshot(context.Background())
	if err != nil || snap.Workspace.State != core.WorkspaceReadyToMerge {
		t.Fatalf("workspace %v, %v", snap.Workspace.State, err)
	}
	e.pushNodeBranch()
	merge := e.git(e.bare(), "-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", "-p", "main", "-m", "Merge PR", "main^{tree}")
	e.git(e.bare(), "update-ref", "refs/heads/main", merge)
	if before != nil {
		before(e, merge)
	}
	if err := e.scm.MergeAs(snap.Workspace.PR.Ref, merge); err != nil {
		t.Fatal(err)
	}
	e.drain()
	return e, merge
}

func (e *env) branchesDeleted() []string {
	e.t.Helper()
	var got []string
	for _, ev := range e.events(contracts.EventBranchesDeleted) {
		var p contracts.BranchesDeleted
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			e.t.Fatal(err)
		}
		got = append(got, p.Branches...)
	}
	slices.Sort(got)
	return got
}

// The merge of the milestone on main tags the merge commit with an annotated
// tag on the remote, deletes the branches of the workspace, and journals both.
func TestMergedMilestoneIsTaggedAndItsBranchesDeleted(t *testing.T) {
	e, merge := taggedEnv(t, "v1.0.0", nil)
	snap, _ := e.db.Snapshot(context.Background())
	if snap.Workspace.State != core.WorkspaceMerged || len(e.events(contracts.EventEffectFailed)) != 0 {
		t.Fatalf("workspace %s, failed effects %d", snap.Workspace.State, len(e.events(contracts.EventEffectFailed)))
	}
	if typ := e.git(e.bare(), "cat-file", "-t", "refs/tags/v1.0.0"); typ != "tag" {
		t.Errorf("the tag is a %q, want an annotated tag", typ)
	}
	if got := e.git(e.bare(), "rev-parse", "refs/tags/v1.0.0^{commit}"); got != merge {
		t.Errorf("tag at %s, want the merge commit %s", got, merge)
	}
	if msg := e.git(e.bare(), "tag", "-n1", "v1.0.0"); !strings.Contains(msg, "Slice release") {
		t.Errorf("tag message %q", msg)
	}
	tagged := e.events(contracts.EventMilestoneTagged)
	if len(tagged) != 1 {
		t.Fatalf("milestone.tagged = %d", len(tagged))
	}
	var p contracts.MilestoneTagged
	_ = json.Unmarshal(tagged[0].Payload, &p)
	if p.Tag != "v1.0.0" || p.SHA != merge {
		t.Errorf("milestone.tagged = %+v", p)
	}
	if got := e.branchesDeleted(); !slices.Equal(got, []string{"issue/1-agenda-api", "milestone/v1"}) {
		t.Errorf("deleted branches = %v", got)
	}
	if e.git(e.bare(), "for-each-ref", "refs/heads/milestone", "refs/heads/issue") != "" {
		t.Error("branches of the workspace are still on the remote")
	}
}

// A tag already on the merge commit counts as done: the effect repeats without
// failing (a crash after the push), and the event is still journaled.
func TestTagAlreadyOnTheMergeCommitCountsAsDone(t *testing.T) {
	e, merge := taggedEnv(t, "v1.0.0", func(e *env, merge string) {
		e.git(e.bare(), "-c", "user.name=t", "-c", "user.email=t@t", "tag", "-a", "-m", "earlier run", "v1.0.0", merge)
	})
	if len(e.events(contracts.EventEffectFailed)) != 0 || len(e.events(contracts.EventMilestoneTagged)) != 1 {
		t.Errorf("failed %d, tagged %d", len(e.events(contracts.EventEffectFailed)), len(e.events(contracts.EventMilestoneTagged)))
	}
	if msg := e.git(e.bare(), "tag", "-n1", "v1.0.0"); !strings.Contains(msg, "earlier run") {
		t.Errorf("the tag was rewritten: %q", msg)
	}
	if got := e.git(e.bare(), "rev-parse", "refs/tags/v1.0.0^{commit}"); got != merge {
		t.Errorf("tag at %s", got)
	}
}

// A tag at another commit is an error with a notification, and it is never
// overwritten; the branches are still deleted.
func TestTagAtAnotherCommitIsAnErrorAndNotOverwritten(t *testing.T) {
	var other string
	e, merge := taggedEnv(t, "v1.0.0", func(e *env, merge string) {
		other = e.git(e.bare(), "rev-parse", merge+"^")
		e.git(e.bare(), "tag", "v1.0.0", other)
	})
	failed := e.events(contracts.EventEffectFailed)
	if len(failed) != 1 || !strings.Contains(string(failed[0].Payload), "git.tag_milestone") {
		t.Fatalf("failed effects = %d", len(failed))
	}
	if got := e.git(e.bare(), "rev-parse", "refs/tags/v1.0.0"); got != other || other == merge {
		t.Errorf("tag moved to %s", got)
	}
	_, sent := e.snapshot()
	if last := sent[len(sent)-1]; !strings.Contains(last.Title, "git.tag_milestone") {
		t.Errorf("no notification of the failed tag: %+v", last)
	}
	if len(e.events(contracts.EventMilestoneTagged)) != 0 {
		t.Error("milestone.tagged for a tag that was not made")
	}
	if got := e.branchesDeleted(); !slices.Contains(got, "milestone/v1") {
		t.Errorf("deleted branches = %v", got)
	}
}

// Without a tag in the plan, only the branches are cleaned up.
func TestMergedMilestoneWithoutATagOnlyDeletesBranches(t *testing.T) {
	e, _ := taggedEnv(t, "", nil)
	if e.git(e.bare(), "tag", "--list") != "" || len(e.events(contracts.EventMilestoneTagged)) != 0 {
		t.Error("a tag was made without one in the plan")
	}
	if got := e.branchesDeleted(); !slices.Equal(got, []string{"issue/1-agenda-api", "milestone/v1"}) {
		t.Errorf("deleted branches = %v", got)
	}
}
