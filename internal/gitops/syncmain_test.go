package gitops

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// hotfix pushes a commit to main of the remote, from a clone.
func hotfix(t *testing.T, g *Git, r Remote, files map[string]string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	git(t, g, filepath.Dir(other), "clone", "-q", "-b", "main", r.URL, other)
	sha := commit(t, g, other, files)
	git(t, g, other, "push", "-q", "origin", "main")
	return sha
}

func TestMergeMainBringsTheHotfixWithoutMovingTheBranch(t *testing.T) {
	ctx := context.Background()
	g := newGit()
	repo, r := withRemote(t, g)
	tip := git(t, g, repo, "rev-parse", "milestone/v1")
	main := hotfix(t, g, r, map[string]string{"fix.txt": "fix\n"})

	m, err := g.MergeMain(ctx, repo, r, "main", "milestone/v1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Main != main || m.Tip != tip || m.Commit == "" || m.Conflict != nil {
		t.Fatalf("merge = %+v, main %s tip %s", m, main, tip)
	}
	if got := git(t, g, repo, "log", "-1", "--format=%s", m.Commit); got != "sync main "+main[:7] {
		t.Fatalf("message = %q", got)
	}
	if parents := git(t, g, repo, "log", "-1", "--format=%P", m.Commit); parents != tip+" "+main {
		t.Fatalf("parents = %q", parents)
	}
	if got := git(t, g, repo, "rev-parse", "milestone/v1"); got != tip {
		t.Fatalf("the branch moved before the gates: %s", got)
	}

	if err := g.AdvanceBranch(ctx, repo, m, "milestone/v1"); err != nil {
		t.Fatal(err)
	}
	if got := git(t, g, repo, "rev-parse", "milestone/v1"); got != m.Commit {
		t.Fatalf("branch = %s, want %s", got, m.Commit)
	}
	// Main is in the branch now: nothing to bring, no commit.
	again, err := g.MergeMain(ctx, repo, r, "main", "milestone/v1")
	if err != nil || again.Commit != "" || again.Conflict != nil {
		t.Fatalf("again = %+v, %v", again, err)
	}
}

func TestMergeMainWithoutNewsMakesNoCommit(t *testing.T) {
	g := newGit()
	repo, r := withRemote(t, g)
	m, err := g.MergeMain(context.Background(), repo, r, "main", "milestone/v1")
	if err != nil || m.Commit != "" || m.Conflict != nil {
		t.Fatalf("merge = %+v, %v", m, err)
	}
}

func TestMergeMainConflictTouchesNothing(t *testing.T) {
	ctx := context.Background()
	g := newGit()
	repo, r := withRemote(t, g)
	git(t, g, repo, "checkout", "-q", "milestone/v1")
	commit(t, g, repo, map[string]string{"README.md": "milestone\n", "ok.txt": "ok\n"})
	git(t, g, repo, "checkout", "-q", "main")
	tip := git(t, g, repo, "rev-parse", "milestone/v1")
	hotfix(t, g, r, map[string]string{"README.md": "main\n"})

	m, err := g.MergeMain(ctx, repo, r, "main", "milestone/v1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Commit != "" || !slices.Equal(m.Conflict, []string{"README.md"}) {
		t.Fatalf("merge = %+v", m)
	}
	if got := git(t, g, repo, "rev-parse", "milestone/v1"); got != tip {
		t.Fatalf("the milestone moved: %s", got)
	}
}

func TestAdvanceBranchRefusesAMovedBranch(t *testing.T) {
	ctx := context.Background()
	g := newGit()
	repo, r := withRemote(t, g)
	hotfix(t, g, r, map[string]string{"fix.txt": "fix\n"})
	m, err := g.MergeMain(ctx, repo, r, "main", "milestone/v1")
	if err != nil {
		t.Fatal(err)
	}
	git(t, g, repo, "checkout", "-q", "milestone/v1")
	git(t, g, repo, "checkout", "-q", "--detach")
	git(t, g, repo, "update-ref", "refs/heads/milestone/v1", commit(t, g, repo, map[string]string{"x.txt": "x\n"}))
	err = g.AdvanceBranch(ctx, repo, m, "milestone/v1")
	if err == nil || strings.Contains(git(t, g, repo, "log", "-1", "--format=%s", "milestone/v1"), "sync main") {
		t.Fatalf("a moved branch was advanced: %v", err)
	}
}

// The sync of main happens while two sessions are in flight: the fetch, the
// merge commit and the move of the milestone branch are writes Kluzo makes, so
// neither session is told it tampered, and main stays as it was.
func TestMergeMainWithTwoSessionsInFlight(t *testing.T) {
	ctx := context.Background()
	g := newGit()
	repo, r := withRemote(t, g)
	a, err := g.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	main := git(t, g, repo, "rev-parse", "refs/heads/main")
	hotfix(t, g, r, map[string]string{"fix.txt": "fix\n"})
	m, err := g.MergeMain(ctx, repo, r, "main", "milestone/v1")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.AdvanceBranch(ctx, repo, m, "milestone/v1"); err != nil {
		t.Fatal(err)
	}
	allowed := []string{"refs/heads/milestone/v1"}
	if err := g.Check(ctx, a, allowed...); err != nil {
		t.Errorf("first session: %v", err)
	}
	if err := g.Check(ctx, b, allowed...); err != nil {
		t.Errorf("second session: %v", err)
	}
	if got := git(t, g, repo, "rev-parse", "refs/heads/main"); got != main {
		t.Errorf("main = %s, want %s", got, main)
	}
	if got := git(t, g, repo, "rev-parse", "refs/heads/milestone/v1"); got != m.Commit {
		t.Errorf("the sync was undone: milestone at %s, want %s", got, m.Commit)
	}
}

// A milestone that started from another one (base: in the plan) takes main
// without conflict once the base is merged into it: the history of the base is
// already in the milestone (AC4 of the base).
func TestMergeMainAfterTheBaseWasMerged(t *testing.T) {
	ctx := context.Background()
	g := newGit()
	repo, r := withRemote(t, g) // main and milestone/v1, the base
	git(t, g, repo, "checkout", "-q", "milestone/v1")
	commit(t, g, repo, map[string]string{"base.txt": "base\n", "README.md": "base\n"})
	git(t, g, repo, "checkout", "-q", "-b", "milestone/v2")
	child := commit(t, g, repo, map[string]string{"child.txt": "child\n"})
	git(t, g, repo, "checkout", "-q", "main")
	if err := g.Push(ctx, repo, r, "refs/heads/milestone/v1:refs/heads/milestone/v1", "refs/heads/milestone/v2:refs/heads/milestone/v2"); err != nil {
		t.Fatal(err)
	}
	// The human merges the base into main, with a merge commit.
	git(t, g, repo, "-c", "user.name=test", "-c", "user.email=test@example.com", "merge", "-q", "--no-ff", "-m", "merge v1", "milestone/v1")
	main := git(t, g, repo, "rev-parse", "main")
	if err := g.Push(ctx, repo, r, "refs/heads/main:refs/heads/main"); err != nil {
		t.Fatal(err)
	}

	m, err := g.MergeMain(ctx, repo, r, "main", "milestone/v2")
	if err != nil {
		t.Fatal(err)
	}
	if m.Conflict != nil || m.Commit == "" || m.Main != main || m.Tip != child {
		t.Fatalf("merge = %+v, main %s tip %s", m, main, child)
	}
	if err := g.AdvanceBranch(ctx, repo, m, "milestone/v2"); err != nil {
		t.Fatal(err)
	}
	if got := git(t, g, repo, "show", "milestone/v2:base.txt"); got != "base" {
		t.Errorf("base.txt = %q", got)
	}
	if got := git(t, g, repo, "show", "milestone/v2:child.txt"); got != "child" {
		t.Errorf("child.txt = %q", got)
	}
}
