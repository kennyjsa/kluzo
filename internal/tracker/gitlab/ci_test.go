package gitlab

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/contracttest"
)

func (h *harness) ciEnv(prefix string) contracttest.Env {
	env := h.scmEnv(prefix)
	env.CI = h.a
	env.Report = func(_ *testing.T, sha string, run ports.CheckRun) {
		h.f.setStatus(sha, run.Name, map[string]string{
			ports.CheckPassed: "success", ports.CheckFailed: "failed", ports.CheckPending: "running", ports.CheckError: "unknown",
		}[run.State], run.URL)
	}
	return env
}

// The adapter passes the same CI suite as the in-memory fake.
func TestAdapterPassesTheCIContract(t *testing.T) {
	contracttest.RunCI(t, newHarness(t).ciEnv("c1"))
}

// Every GitLab status, on a job and on the pipeline of the commit, maps to the
// state the GitHub adapter reports for the same outcome.
func TestMapsEveryStatusToTheSameStatesAsGitHub(t *testing.T) {
	cases := map[string]string{
		"success": ports.CheckPassed, "skipped": ports.CheckPassed,
		"failed": ports.CheckFailed, "canceled": ports.CheckFailed,
		"running": ports.CheckPending, "pending": ports.CheckPending, "created": ports.CheckPending, "manual": ports.CheckPending,
		"something-new": ports.CheckError,
	}
	for status, want := range cases {
		t.Run(status, func(t *testing.T) {
			h := newHarness(t)
			sha := h.f.commit("issue/1")
			h.f.addPipeline(sha, "success") // an older pipeline does not count
			h.f.addPipeline(sha, status)
			h.f.setStatus(sha, "build", status, "https://gitlab.test/jobs/1")
			got, err := h.a.Checks(context.Background(), sha, []string{PipelineCheck, "build"})
			if err != nil {
				t.Fatal(err)
			}
			wantRuns := []ports.CheckRun{
				{Name: PipelineCheck, State: want, URL: "https://gitlab.test/pipelines/" + sha[:7]},
				{Name: "build", State: want, URL: "https://gitlab.test/jobs/1"},
			}
			if diff := cmp.Diff(wantRuns, got); diff != "" {
				t.Errorf("Checks (-want +got):\n%s", diff)
			}
		})
	}
}

// The pipeline of a merge request runs on the head commit of its branch, so the
// head sha of the MR reads the MR's pipeline.
func TestReadsThePipelineOfTheMergeRequestByItsHeadSHA(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.a.EnsureBranch(ctx, "issue/9", "main"); err != nil {
		t.Fatal(err)
	}
	sha := h.f.commit("issue/9")
	pr := openMR(t, h, "issue/9", "main", "mr/9")
	h.f.addPipeline(sha, "failed")
	got, err := h.a.Checks(ctx, pr.HeadSHA, []string{PipelineCheck})
	if err != nil || len(got) != 1 || got[0].State != ports.CheckFailed {
		t.Errorf("Checks = %+v, %v; want the failed pipeline", got, err)
	}
}

func TestACommitWithoutPipelineIsPending(t *testing.T) {
	h := newHarness(t)
	got, err := h.a.Checks(context.Background(), h.f.commit("issue/2"), []string{PipelineCheck})
	if err != nil || len(got) != 1 || got[0].State != ports.CheckPending {
		t.Errorf("Checks = %+v, %v", got, err)
	}
}

func TestChecksOfAnUnknownCommitAreNotFound(t *testing.T) {
	h := newHarness(t)
	h.f.failWith, h.f.echo = 404, "404 Not found"
	if _, err := h.a.Checks(context.Background(), fakeSHA(5), nil); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// WaitChecks reads once per poll interval, stops when nothing is pending, and
// gives up, with the last reading, at the timeout.
func TestWaitChecks(t *testing.T) {
	newWaiter := func(t *testing.T) (*harness, *Adapter) {
		h := newHarness(t)
		a, err := New(Options{
			Project: "acme/payments", Token: fakeToken, BaseURL: h.f.srv.URL, HTTPClient: h.f.srv.Client(), Clock: h.clock,
			CITimeout: 10 * time.Minute, CIPollInterval: time.Minute,
			Sleep: func(_ context.Context, d time.Duration) error {
				h.sleeps = append(h.sleeps, d)
				h.clock.Advance(d)
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return h, a
	}

	t.Run("returns at once when nothing is pending", func(t *testing.T) {
		h, a := newWaiter(t)
		sha := h.f.commit("issue/3")
		h.f.addPipeline(sha, "success")
		got, err := a.WaitChecks(context.Background(), sha, []string{PipelineCheck})
		if err != nil || got[0].State != ports.CheckPassed || len(h.sleeps) != 0 {
			t.Errorf("got %+v, %v, sleeps %v", got, err, h.sleeps)
		}
	})

	t.Run("waits until the pipeline finishes", func(t *testing.T) {
		h, a := newWaiter(t)
		sha := h.f.commit("issue/4")
		h.f.addPipeline(sha, "running")
		a.sleep = func(_ context.Context, d time.Duration) error {
			h.sleeps = append(h.sleeps, d)
			h.clock.Advance(d)
			if len(h.sleeps) == 3 {
				h.f.addPipeline(sha, "failed")
			}
			return nil
		}
		got, err := a.WaitChecks(context.Background(), sha, []string{PipelineCheck})
		if err != nil || got[0].State != ports.CheckFailed {
			t.Fatalf("got %+v, %v", got, err)
		}
		if len(h.sleeps) != 3 || h.sleeps[0] != time.Minute || h.f.countRequests("/api/v4/projects/acme%2Fpayments/pipelines") != 4 {
			t.Errorf("sleeps = %v, pipeline reads = %d; want 3 sleeps of a minute and 4 reads", h.sleeps, h.f.countRequests("/api/v4/projects/acme%2Fpayments/pipelines"))
		}
	})

	t.Run("gives up at the timeout without hammering the API", func(t *testing.T) {
		h, a := newWaiter(t)
		sha := h.f.commit("issue/5")
		h.f.addPipeline(sha, "running")
		got, err := a.WaitChecks(context.Background(), sha, []string{PipelineCheck})
		if err != nil || got[0].State != ports.CheckPending {
			t.Fatalf("got %+v, %v", got, err)
		}
		if reads := h.f.countRequests("/api/v4/projects/acme%2Fpayments/pipelines"); reads != 10 {
			t.Errorf("reads = %d, want 10 (one a minute for ten minutes)", reads)
		}
	})

	t.Run("a cancelled context ends the wait", func(t *testing.T) {
		h, a := newWaiter(t)
		sha := h.f.commit("issue/6")
		h.f.addPipeline(sha, "running")
		boom := errors.New("cancelled")
		a.sleep = func(context.Context, time.Duration) error { return boom }
		if _, err := a.WaitChecks(context.Background(), sha, nil); !errors.Is(err, boom) {
			t.Errorf("err = %v, want the sleep error", err)
		}
	})
}

func TestLogURL(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if u, err := h.a.LogURL(ctx, ports.CheckRun{Name: "build", URL: "https://gitlab.test/jobs/1"}); err != nil || u != "https://gitlab.test/jobs/1" {
		t.Errorf("LogURL = %q, %v", u, err)
	}
	if _, err := h.a.LogURL(ctx, ports.CheckRun{Name: "build"}); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}
