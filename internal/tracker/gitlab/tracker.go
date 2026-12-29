package gitlab

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/kennyjsa/kluzo/internal/ports"
)

// glMilestone and glIssue are the fields read from the API.
type glMilestone struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	State       string `json:"state"` // "active" | "closed"
	WebURL      string `json:"web_url"`
}

type glIssue struct {
	IID         int      `json:"iid"`
	ProjectID   int      `json:"project_id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	State       string   `json:"state"` // "opened" | "closed"
	Labels      []string `json:"labels"`
	Milestone   *struct {
		ID int `json:"id"`
	} `json:"milestone"`
	WebURL string `json:"web_url"`
}

func toMilestone(m glMilestone) ports.Milestone {
	state := "open"
	if m.State == "closed" {
		state = "closed"
	}
	return ports.Milestone{Ref: strconv.Itoa(m.ID), Title: m.Title, Description: m.Description, State: state, URL: m.WebURL}
}

func toIssue(is glIssue) ports.Issue {
	state := ports.IssueOpen
	if is.State == "closed" {
		state = ports.IssueClosed
	}
	out := ports.Issue{
		Ref: strconv.Itoa(is.IID), Title: is.Title, Body: is.Description, State: state,
		Labels: is.Labels, URL: is.WebURL,
	}
	if is.Milestone != nil {
		out.MilestoneRef = strconv.Itoa(is.Milestone.ID)
	}
	return out
}

// Milestone reads a milestone by its id.
func (a *Adapter) Milestone(ctx context.Context, ref string) (ports.Milestone, error) {
	n, err := ports.RefNumber("milestone", ref)
	if err != nil {
		return ports.Milestone{}, err
	}
	var m glMilestone
	if _, err := a.get(ctx, "/milestones/"+strconv.Itoa(n), nil, &m); err != nil {
		return ports.Milestone{}, a.fail("get milestone "+ref, err)
	}
	return toMilestone(m), nil
}

// MilestonesByTitle lists the milestones, open or closed, whose title is
// exactly title, oldest first.
func (a *Adapter) MilestonesByTitle(ctx context.Context, title string) ([]ports.Milestone, error) {
	// The API filters by exact title, but a self-managed version may match
	// loosely, so the title is checked again.
	raw, err := list[glMilestone](ctx, a, "/milestones", url.Values{"title": {title}})
	if err != nil {
		return nil, a.fail("list milestones titled "+title, err)
	}
	slices.SortFunc(raw, func(x, y glMilestone) int { return x.ID - y.ID })
	var out []ports.Milestone
	for _, m := range raw {
		if m.Title == title {
			out = append(out, toMilestone(m))
		}
	}
	return out, nil
}

// MilestoneIssues lists every issue of the milestone, open or closed, oldest first.
func (a *Adapter) MilestoneIssues(ctx context.Context, ref string) ([]ports.Issue, error) {
	n, err := ports.RefNumber("milestone", ref)
	if err != nil {
		return nil, err
	}
	raw, err := list[glIssue](ctx, a, "/milestones/"+strconv.Itoa(n)+"/issues", nil)
	if err != nil {
		return nil, a.fail("list issues of milestone "+ref, err)
	}
	slices.SortFunc(raw, func(x, y glIssue) int { return x.IID - y.IID }) // iids grow with creation
	out := make([]ports.Issue, len(raw))
	for i, is := range raw {
		out[i] = toIssue(is)
	}
	return out, nil
}

// Issue reads an issue by its iid.
func (a *Adapter) Issue(ctx context.Context, ref string) (ports.Issue, error) {
	is, err := a.getIssue(ctx, ref)
	if err != nil {
		return ports.Issue{}, err
	}
	return toIssue(is), nil
}

func (a *Adapter) getIssue(ctx context.Context, ref string) (glIssue, error) {
	n, err := ports.RefNumber("issue", ref)
	if err != nil {
		return glIssue{}, err
	}
	var is glIssue
	if _, err := a.get(ctx, "/issues/"+strconv.Itoa(n), nil, &is); err != nil {
		return glIssue{}, a.fail("get issue "+ref, err)
	}
	return is, nil
}

// Dependencies returns what blocks the issue: the "is blocked by" links
// (GitLab Premium) and the "Depende de:" and contract lines of the
// description. Without Premium the API refuses the links, and the description
// alone gives the dependencies, as the GitHub adapter does without native links.
func (a *Adapter) Dependencies(ctx context.Context, issueRef string) ([]ports.Dependency, error) {
	is, err := a.getIssue(ctx, issueRef)
	if err != nil {
		return nil, err
	}
	blockers, err := a.nativeBlockers(ctx, is)
	if err != nil {
		return nil, a.fail("list dependencies of issue "+issueRef, err)
	}
	return ports.DependenciesOf(issueRef, blockers, is.Description), nil
}

// nativeBlockers lists the iids of the issues of this project that block the
// issue, through its links. A blocker of another project has no ref here.
func (a *Adapter) nativeBlockers(ctx context.Context, is glIssue) ([]string, error) {
	links, err := list[struct {
		IID       int    `json:"iid"`
		ProjectID int    `json:"project_id"`
		LinkType  string `json:"link_type"`
	}](ctx, a, "/issues/"+strconv.Itoa(is.IID)+"/links", nil)
	if isStatus(err, http.StatusForbidden) {
		return nil, nil // the plan has no blocking links
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range links {
		if l.LinkType == "is_blocked_by" && l.ProjectID == is.ProjectID {
			out = append(out, strconv.Itoa(l.IID))
		}
	}
	return out, nil
}
