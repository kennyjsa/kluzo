package gitlab

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/contracttest"
)

var epoch = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

type harness struct {
	f      *fakeGitLab
	a      *Adapter
	clock  *clock.Manual
	sleeps []time.Duration
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{f: newFakeGitLab(t), clock: clock.NewManual(epoch)}
	h.a = h.adapter(t, fakeToken)
	return h
}

func (h *harness) adapter(t *testing.T, token string) *Adapter {
	t.Helper()
	a, err := New(Options{
		Project: "acme/payments", Token: token, BaseURL: h.f.srv.URL, HTTPClient: h.f.srv.Client(),
		Clock: h.clock, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sleep: func(_ context.Context, d time.Duration) error { h.sleeps = append(h.sleeps, d); return nil },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

// seed fills the fake with the fixtures of the read suite: five issues (more
// than a page), labels, a closed one, and dependencies of every origin. It
// returns the suite's environment.
func (h *harness) seed() contracttest.ReadEnv {
	f := h.f
	ms := f.addMilestone("v0.2", "active")
	other := f.addMilestone("v0.3", "active")
	i1 := f.addIssue(ms, "Plain", "no dependencies", "opened", "area/core")
	i2 := f.addIssue(ms, "Native", "blocked by a link", "opened", "orch/ready", "area/web")
	i3 := f.addIssue(ms, "Written", "Does it.\nDepende de: #1, #2\nContrato: #1", "opened")
	i4 := f.addIssue(ms, "Both", "Depende de: #2", "closed", "orch/done")
	f.addIssue(other, "Elsewhere", "not in the milestone", "opened")
	i6 := f.addIssue(ms, "Cross", "Depende de: #3", "opened")
	f.block(i2, fakeLink{IID: i1, ProjectID: fakeProject, LinkType: "is_blocked_by"})
	f.block(i2, fakeLink{IID: i3, ProjectID: fakeProject, LinkType: "blocks"})     // i2 blocks i3: not a blocker of i2
	f.block(i2, fakeLink{IID: i4, ProjectID: fakeProject, LinkType: "relates_to"}) // only related
	f.block(i4, fakeLink{IID: i2, ProjectID: fakeProject, LinkType: "is_blocked_by"})
	f.block(i6, fakeLink{IID: 9, ProjectID: 7, LinkType: "is_blocked_by"}) // another project

	issue := func(iid int, title, body, state string, labels ...string) ports.Issue {
		return ports.Issue{Ref: itoa(iid), Title: title, Body: body, State: state, Labels: labels, MilestoneRef: itoa(ms), URL: "https://gitlab.test/issues/" + itoa(iid)}
	}
	dep := func(from, to int, kind contracts.EdgeKind, source string) ports.Dependency {
		return ports.Dependency{FromRef: itoa(from), ToRef: itoa(to), Kind: kind, Source: source}
	}
	return contracttest.ReadEnv{
		Tracker:   h.a,
		Milestone: ports.Milestone{Ref: itoa(ms), Title: "v0.2", Description: "about v0.2", State: "open", URL: "https://gitlab.test/milestones/" + itoa(ms)},
		Issues: []ports.Issue{
			issue(i1, "Plain", "no dependencies", "open", "area/core"),
			issue(i2, "Native", "blocked by a link", "open", "orch/ready", "area/web"),
			issue(i3, "Written", "Does it.\nDepende de: #1, #2\nContrato: #1", "open"),
			issue(i4, "Both", "Depende de: #2", "closed", "orch/done"),
			issue(i6, "Cross", "Depende de: #3", "open"),
		},
		Dependencies: map[string][]ports.Dependency{
			itoa(i2): {dep(i1, i2, contracts.EdgeBlocks, ports.SourceNative)},
			itoa(i3): {dep(i1, i3, contracts.EdgeBlocks, ports.SourceDescription), dep(i2, i3, contracts.EdgeBlocks, ports.SourceDescription), dep(i1, i3, contracts.EdgeContract, ports.SourceDescription)},
			itoa(i4): {dep(i2, i4, contracts.EdgeBlocks, ports.SourceNative)},
			itoa(i6): {dep(i3, i6, contracts.EdgeBlocks, ports.SourceDescription)},
		},
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// With the blocking links (Premium) the adapter passes the read contract.
func TestAdapterPassesTheReadContract(t *testing.T) {
	contracttest.RunTrackerRead(t, newHarness(t).seed())
}

// Without them (Free) the links answer 403 and the description alone gives the
// dependencies: the same ones the GitHub adapter reads from a description.
func TestDependenciesWithoutPremiumComeFromTheDescription(t *testing.T) {
	h := newHarness(t)
	env := h.seed()
	h.f.premium = false
	env.Dependencies["2"] = nil
	env.Dependencies["4"] = []ports.Dependency{{FromRef: "2", ToRef: "4", Kind: contracts.EdgeBlocks, Source: ports.SourceDescription}}
	contracttest.RunTrackerRead(t, env)
}

func TestReadsEveryPage(t *testing.T) {
	h := newHarness(t)
	env := h.seed()
	got, err := h.a.MilestoneIssues(context.Background(), env.Milestone.Ref)
	if err != nil || len(got) != 5 {
		t.Fatalf("MilestoneIssues = %d issues, %v; want 5", len(got), err)
	}
	var pages []string
	for _, r := range h.f.requests {
		if strings.Contains(r, "/issues?") {
			pages = append(pages, r[strings.Index(r, "page="):strings.Index(r, "&")])
		}
	}
	if want := []string{"page=1", "page=2", "page=3"}; !slices.Equal(pages, want) {
		t.Errorf("pages requested = %v, want %v", pages, want)
	}
}

func TestWaitsOutTheRateLimit(t *testing.T) {
	h := newHarness(t)
	env := h.seed()
	h.f.limited, h.f.retryAfter = 2, "3"
	if _, err := h.a.Milestone(context.Background(), env.Milestone.Ref); err != nil {
		t.Fatal(err)
	}
	if want := []time.Duration{4 * time.Second, 4 * time.Second}; !slices.Equal(h.sleeps, want) {
		t.Errorf("waited %v, want %v", h.sleeps, want)
	}

	// Without Retry-After the wait is until RateLimit-Reset.
	h.sleeps = nil
	h.f.limited, h.f.retryAfter = 1, ""
	h.f.resetAt = epoch.Add(30 * time.Second)
	if _, err := h.a.Milestone(context.Background(), env.Milestone.Ref); err != nil {
		t.Fatal(err)
	}
	if want := []time.Duration{31 * time.Second}; !slices.Equal(h.sleeps, want) {
		t.Errorf("waited %v, want %v", h.sleeps, want)
	}
}

// A refusal that would take too long is returned, not permanent: the outbox retries it.
func TestGivesUpOnALongRateLimit(t *testing.T) {
	h := newHarness(t)
	env := h.seed()
	h.f.limited, h.f.retryAfter = 1, "86400"
	_, err := h.a.Milestone(context.Background(), env.Milestone.Ref)
	if err == nil || ports.IsPermanent(err) || len(h.sleeps) != 0 {
		t.Errorf("err = %v, sleeps = %v; want a retryable error and no wait", err, h.sleeps)
	}
}

func TestErrorsAreClassifiedAndRedacted(t *testing.T) {
	h := newHarness(t)
	h.seed()
	ctx := context.Background()

	_, err := h.adapter(t, "glpat-wrong").Milestone(ctx, "100")
	if !errors.Is(err, ports.ErrPermanent) {
		t.Errorf("wrong token: err = %v, want ErrPermanent", err)
	}
	for name, err := range map[string]error{
		"milestone ref": second(h.a.Milestone(ctx, "v0.2")),
		"issue ref":     second(h.a.Issue(ctx, "0")),
	} {
		if !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	h.f.echoToken = true
	if _, err := h.adapter(t, fakeToken).Milestone(ctx, "999999"); err == nil || strings.Contains(err.Error(), fakeToken) {
		t.Errorf("err = %v; the token must be masked", err)
	}
}

func TestNewChecksItsOptions(t *testing.T) {
	for name, opts := range map[string]Options{
		"no project": {Token: "t"},
		"no token":   {Project: "a/b"},
		"bad url":    {Project: "a/b", Token: "t", BaseURL: "gitlab"},
	} {
		if _, err := New(opts); err == nil {
			t.Errorf("%s: New succeeded", name)
		}
	}
}

func second[T any](_ T, err error) error { return err }
