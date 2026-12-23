package gitlab

import (
	"context"
	"fmt"
	"net/url"
	"slices"

	"github.com/kennyjsa/kluzo/internal/ports"
)

var _ ports.CI = (*Adapter)(nil)

// PipelineCheck is the name of the check that stands for the whole pipeline of
// the commit, which is also the pipeline of the merge request of that commit.
const PipelineCheck = "pipeline"

type glStatus struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	TargetURL string `json:"target_url"`
}

type glPipeline struct {
	Status string `json:"status"`
	WebURL string `json:"web_url"`
}

// Checks implements ports.CI with the latest status of every job (and external
// status) of the commit, plus PipelineCheck for the newest pipeline.
func (a *Adapter) Checks(ctx context.Context, sha string, required []string) ([]ports.CheckRun, error) {
	statuses, err := list[glStatus](ctx, a, "/repository/commits/"+url.PathEscape(sha)+"/statuses", nil)
	if err != nil {
		return nil, a.fail("get statuses of "+sha, err)
	}
	var pipelines []glPipeline
	if _, err := a.get(ctx, "/pipelines", url.Values{"sha": {sha}, "order_by": {"id"}, "sort": {"desc"}, "per_page": {"1"}}, &pipelines); err != nil {
		return nil, a.fail("get pipelines of "+sha, err)
	}
	var runs []ports.CheckRun
	for _, p := range pipelines {
		runs = append(runs, ports.CheckRun{Name: PipelineCheck, State: checkState(p.Status), URL: p.WebURL})
	}
	for _, s := range statuses {
		runs = append(runs, ports.CheckRun{Name: s.Name, State: checkState(s.Status), URL: s.TargetURL})
	}
	return ports.SelectChecks(runs, required), nil
}

// checkState maps a GitLab status to a port state, as the GitHub adapter does:
// skipped counts as passed, canceled as failed, anything still on its way
// (including a manual job nobody started) as pending.
func checkState(s string) string {
	switch s {
	case "success", "skipped":
		return ports.CheckPassed
	case "failed", "canceled", "canceling":
		return ports.CheckFailed
	case "created", "waiting_for_resource", "preparing", "pending", "running", "scheduled", "manual":
		return ports.CheckPending
	}
	return ports.CheckError
}

// WaitChecks reads the checks until none is pending, the timeout
// (Options.CITimeout) has passed on the adapter's clock, or ctx ends. It reads
// once per Options.CIPollInterval, and each read goes through the rate limiter.
// When the time is up it returns the last reading, still with pending checks.
func (a *Adapter) WaitChecks(ctx context.Context, sha string, required []string) ([]ports.CheckRun, error) {
	deadline := a.clock.Now().Add(a.ciTimeout)
	for {
		runs, err := a.Checks(ctx, sha, required)
		if err != nil || !slices.ContainsFunc(runs, isPending) || !a.clock.Now().Add(a.ciInterval).Before(deadline) {
			return runs, err
		}
		if err := a.sleep(ctx, a.ciInterval); err != nil {
			return nil, err
		}
	}
}

func isPending(r ports.CheckRun) bool { return r.State == ports.CheckPending }

// LogURL implements ports.CI: the page where the job shows its log.
func (a *Adapter) LogURL(_ context.Context, check ports.CheckRun) (string, error) {
	if check.URL == "" {
		return "", a.fail("log url", fmt.Errorf("check %s has no log: %w", check.Name, ports.ErrNotFound))
	}
	return check.URL, nil
}
