package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// LoadGraph reads the plan of a milestone, checks it against the project
// configuration (areas, role overrides), asks the tracker for the issues and
// their dependencies, and builds the graph the scheduler works on (F10). It
// reads only: persistence and events come with the workspace.
type LoadGraph struct{ Tracker ports.Tracker }

// LoadGraphInput names the configuration directory and the tracker milestone.
type LoadGraphInput struct {
	ConfigDir    string // the .kluzo directory
	MilestoneRef string
	// PlanData is the text of the plan, named PlanFile in the errors, when it
	// was not read from the checkout (kluzo plan --plan-ref); nil reads the
	// checkout.
	PlanData []byte
	PlanFile string
}

// LoadGraphOutput is the graph, or the reasons it cannot start. A non-empty
// Problems means the plan is invalid; it is not an error of the use case. Each
// problem names the plan file and the line of the node it is about.
type LoadGraphOutput struct {
	Plan     *config.Plan
	Graph    core.Graph // fit to start only when Problems is empty
	Problems []config.Error
	// Warnings are divergences that do not stop the plan: one per issue whose
	// area/* labels differ from the areas the plan declares, and one per edge
	// that only the plan has.
	Warnings []string
	// PlanOnly are the edges only the plan has: the approval writes them to
	// the tracker. Each also has a warning.
	PlanOnly []core.Edge
}

// Execute loads the plan and builds the graph. The error is reserved for
// failures to reach the tracker.
func (u LoadGraph) Execute(ctx context.Context, in LoadGraphInput) (LoadGraphOutput, error) {
	var out LoadGraphOutput
	m, err := u.Tracker.Milestone(ctx, in.MilestoneRef)
	if err != nil {
		return out, fmt.Errorf("read milestone %s: %w", in.MilestoneRef, err)
	}
	var plan *config.Plan
	if in.PlanData != nil {
		plan, err = config.ParsePlan(in.PlanFile, in.PlanData, m.Title)
	} else {
		plan, err = config.LoadPlan(in.ConfigDir, m.Title)
	}
	var invalid config.Errors
	if errors.As(err, &invalid) {
		out.Problems = invalid
		return out, nil
	} else if err != nil {
		return out, err
	}
	out.Plan = plan

	proj, err := config.Load(in.ConfigDir)
	if errors.As(err, &invalid) {
		out.Problems = invalid // the plan cannot be judged against a broken configuration
		return out, nil
	} else if err != nil {
		return out, err
	}
	out.Problems = plan.CheckProject(proj)

	issues, err := u.Tracker.MilestoneIssues(ctx, in.MilestoneRef)
	if err != nil {
		return out, fmt.Errorf("list issues of milestone %s: %w", in.MilestoneRef, err)
	}
	nodes := planNodes(plan)
	areaProblems, warnings := resolveAreas(plan, proj, nodes, issues)
	out.Problems = append(out.Problems, areaProblems...)
	out.Warnings = warnings
	excluded := map[string]bool{}
	for _, n := range nodes {
		excluded[n.Issue] = n.Excluded
	}
	var deps []ports.Dependency
	for _, is := range issues {
		if excluded[is.Ref] {
			continue
		}
		d, err := u.Tracker.Dependencies(ctx, is.Ref)
		if err != nil {
			return out, fmt.Errorf("read dependencies of issue %s: %w", is.Ref, err)
		}
		deps = append(deps, d...)
	}

	var problems []core.Problem
	out.Graph, problems, out.PlanOnly = core.GraphFromPlan(nodes, issues, deps)
	for _, p := range problems {
		line := 1
		if n, err := strconv.Atoi(p.Node); err == nil {
			line = plan.NodeLine(n)
		}
		out.Problems = append(out.Problems, config.Error{File: plan.File(), Line: line, Key: "nodes", Msg: p.Error()})
	}
	for _, e := range out.PlanOnly {
		out.Warnings = append(out.Warnings, fmt.Sprintf("#%s → #%s (%s) is only in the plan: approving the plan writes it to the tracker", e.From, e.To, e.Kind))
	}
	return out, nil
}

// AreaLabelPrefix starts the labels that name the areas of an issue (ADR 0011).
const AreaLabelPrefix = "area/"

// resolveAreas sets the areas of each node in place. The plan wins when it
// declares areas; otherwise they come from the area/<name> labels of the
// issue, and without labels the node is in shared. A label naming an area that
// kluzo.yaml does not declare is a problem of the plan; a plan that declares
// areas differing from the labels of its issue is a warning.
func resolveAreas(plan *config.Plan, proj *config.Project, nodes []core.PlanNode, issues []ports.Issue) ([]config.Error, []string) {
	labels := map[string][]string{}
	for _, is := range issues {
		for _, l := range is.Labels {
			if name, ok := strings.CutPrefix(l, AreaLabelPrefix); ok && name != "" && !slices.Contains(labels[is.Ref], name) {
				labels[is.Ref] = append(labels[is.Ref], name)
			}
		}
		slices.Sort(labels[is.Ref])
	}
	var problems []config.Error
	var warnings []string
	for i := range nodes {
		n := &nodes[i]
		if n.Excluded {
			continue
		}
		from := labels[n.Issue]
		switch {
		case len(n.Areas) > 0:
			if len(from) > 0 && !slices.Equal(slices.Compact(slices.Sorted(slices.Values(n.Areas))), from) {
				warnings = append(warnings, fmt.Sprintf("#%s: the plan declares areas [%s] but the issue is labeled [%s]; the plan wins", n.Issue, strings.Join(n.Areas, ", "), strings.Join(from, ", ")))
			}
		case len(from) > 0:
			n.Areas = from
			num, _ := strconv.Atoi(n.Issue)
			for _, a := range from {
				if why, unknown := proj.UnknownArea(a); unknown {
					problems = append(problems, config.Error{File: plan.File(), Line: plan.NodeLine(num), Key: "nodes", Msg: fmt.Sprintf("#%s: label %s%s names an area that is %s", n.Issue, AreaLabelPrefix, a, why)})
				}
			}
		default:
			n.Areas = []string{core.SharedArea}
		}
	}
	return problems, warnings
}

// planNodes converts the plan file into what the core judges.
func planNodes(plan *config.Plan) []core.PlanNode {
	refs := func(issues []int) []string {
		out := make([]string, len(issues))
		for i, n := range issues {
			out[i] = strconv.Itoa(n)
		}
		return out
	}
	nodes := make([]core.PlanNode, len(plan.Nodes))
	for i, n := range plan.Nodes {
		nodes[i] = core.PlanNode{
			Issue: strconv.Itoa(n.Issue), Title: n.Title, Areas: n.Areas, Acceptance: n.Acceptance,
			BlocksOn: refs(n.BlocksOn), ContractOn: refs(n.ContractOn), Excluded: n.Excluded,
		}
	}
	return nodes
}
