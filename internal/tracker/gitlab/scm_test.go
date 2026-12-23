package gitlab

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/contracttest"
)

func (h *harness) scmEnv(prefix string) contracttest.Env {
	return contracttest.Env{
		SCM: h.a, Prefix: prefix, BaseBranch: "main",
		Commit: func(_ *testing.T, branch string) string { return h.f.commit(branch) },
		Merge:  func(_ *testing.T, prRef string) { n, _ := strconv.Atoi(prRef); h.f.merge(n) },
	}
}

// The adapter passes the same SCM suite as the in-memory fake: node branch to
// milestone branch, milestone branch to main, merged MRs found again.
func TestAdapterPassesTheSCMContract(t *testing.T) {
	contracttest.RunSCM(t, newHarness(t).scmEnv("t1"))
}

func openMR(t *testing.T, h *harness, head, base, key string) ports.PR {
	t.Helper()
	pr, err := h.a.OpenPR(context.Background(), ports.NewPR{Title: "Kluzo: " + head, Body: "body of " + head, Head: head, Base: base}, key)
	if err != nil {
		t.Fatalf("OpenPR %s -> %s: %v", head, base, err)
	}
	return pr
}

// The node branch goes to the milestone branch, and the milestone branch to
// the main one, each with the title and body of the Kluzo and no marker shown.
func TestOpensTheNodeAndTheMilestoneMRs(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, b := range []string{"milestone/v0.2", "issue/7"} {
		if _, err := h.a.EnsureBranch(ctx, b, "main"); err != nil {
			t.Fatal(err)
		}
	}
	h.f.commit("issue/7")
	node := openMR(t, h, "issue/7", "milestone/v0.2", "mr/node/7")
	h.f.commit("milestone/v0.2")
	ms := openMR(t, h, "milestone/v0.2", "main", "mr/milestone/v0.2")
	if node.Base != "milestone/v0.2" || ms.Base != "main" || node.Ref == ms.Ref {
		t.Errorf("node = %+v, milestone = %+v", node, ms)
	}
	if ms.Title != "Kluzo: milestone/v0.2" || ms.Body != "body of milestone/v0.2" || strings.Contains(ms.Body, "kluzo:idem") {
		t.Errorf("milestone MR = %+v", ms)
	}
	if h.f.mrs[1].Description != "body of milestone/v0.2\n\n<!-- kluzo:idem=mr/milestone/v0.2 -->" {
		t.Errorf("stored description = %q", h.f.mrs[1].Description)
	}
}

// A repeated open creates nothing: it returns the open MR, and a merged one.
func TestOpenMRIsIdempotent(t *testing.T) {
	h := newHarness(t)
	if _, err := h.a.EnsureBranch(context.Background(), "milestone/v0.2", "main"); err != nil {
		t.Fatal(err)
	}
	h.f.commit("milestone/v0.2")
	first := openMR(t, h, "milestone/v0.2", "main", "mr/ms")
	if again := openMR(t, h, "milestone/v0.2", "main", "mr/ms"); again.Ref != first.Ref {
		t.Errorf("repeat = %s, want %s", again.Ref, first.Ref)
	}
	h.f.merge(1)
	merged := openMR(t, h, "milestone/v0.2", "main", "mr/ms")
	if merged.Ref != first.Ref || !merged.Merged || merged.MergeSHA == "" || len(h.f.mrs) != 1 {
		t.Errorf("after merge = %+v with %d MRs, want the merged one only", merged, len(h.f.mrs))
	}
}

// A closed MR of the same branches that this key did not open is not reused.
func TestOpenMRIgnoresAForeignClosedMR(t *testing.T) {
	h := newHarness(t)
	if _, err := h.a.EnsureBranch(context.Background(), "milestone/v0.2", "main"); err != nil {
		t.Fatal(err)
	}
	h.f.commit("milestone/v0.2")
	h.f.addMR("milestone/v0.2", "main", "merged", "an earlier milestone")
	if pr := openMR(t, h, "milestone/v0.2", "main", "mr/ms"); pr.Ref != "2" || pr.State != "open" {
		t.Errorf("PR = %+v, want a new open MR", pr)
	}
}

// Conflict: another MR was opened between the lookup and the create, so GitLab
// answers 409; the adapter returns that one instead of failing.
func TestOpenMRTakesTheOneOpenedMeanwhile(t *testing.T) {
	h := newHarness(t)
	if _, err := h.a.EnsureBranch(context.Background(), "milestone/v0.2", "main"); err != nil {
		t.Fatal(err)
	}
	h.f.commit("milestone/v0.2")
	h.f.racing = true
	pr := openMR(t, h, "milestone/v0.2", "main", "mr/ms")
	if pr.Ref != "1" || len(h.f.mrs) != 1 {
		t.Errorf("PR = %+v with %d MRs, want the one opened meanwhile", pr, len(h.f.mrs))
	}
}

// A 409 with no MR to be found is returned as an error, not swallowed.
func TestOpenMRConflictWithoutAnMRFails(t *testing.T) {
	h := newHarness(t)
	h.f.failWith, h.f.echo = 409, "conflict"
	_, err := h.a.OpenPR(context.Background(), ports.NewPR{Title: "t", Head: "a", Base: "main"}, "mr/x")
	if err == nil || ports.IsPermanent(err) {
		t.Errorf("err = %v, want a retryable error", err)
	}
}

// The branch is created by someone else between our check and our create:
// GitLab answers 400 and the adapter returns the head that exists.
func TestEnsureBranchTakesTheOneCreatedMeanwhile(t *testing.T) {
	h := newHarness(t)
	h.f.taken = "race"
	got, err := h.a.EnsureBranch(context.Background(), "race", "main")
	if err != nil || got != fakeSHA(77) {
		t.Errorf("EnsureBranch = %q, %v; want the head of the other branch", got, err)
	}
}

func TestSCMInvalidInputs(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.a.OpenPR(ctx, ports.NewPR{Title: "t", Head: "a", Base: "main"}, "bad key--"); !errors.Is(err, ports.ErrInvalid) {
		t.Errorf("OpenPR with a bad key: err = %v, want ErrInvalid", err)
	}
	if _, err := h.a.PR(ctx, "x"); !errors.Is(err, ports.ErrInvalid) {
		t.Errorf("PR(x): err = %v, want ErrInvalid", err)
	}
	if err := h.a.UpdatePR(ctx, "999", "b"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("UpdatePR(absent): err = %v, want ErrNotFound", err)
	}
}
