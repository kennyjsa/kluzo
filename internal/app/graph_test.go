package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
)

// A three-issue milestone: #1 → #2 → #3, and #4 left out of Kluzo.
var graphPlan = []string{
	"version: 1",
	"plan_version: 1",
	"milestone: v0.1",
	"nodes:",
	"  - issue: 1",
	"    areas: [store]",
	"    acceptance: [persists]",
	"  - issue: 2",
	"    areas: [core]",
	"    blocks_on: [1]",
	"    acceptance: [schedules, is deterministic]",
	"  - issue: 3",
	"    areas: [shared]",
	"    blocks_on: [2]",
	"    acceptance: [ships]",
	"  - issue: 4",
	"    excluded: true",
}

type graphEnv struct {
	tracker   *fakes.Tracker
	milestone string
	dir       string
}

func newGraphEnv(t *testing.T, planLines ...string) graphEnv {
	t.Helper()
	return newGraphEnvBodies(t, nil, planLines...)
}

// newGraphEnvBodies is newGraphEnv with the descriptions of some issues.
func newGraphEnvBodies(t *testing.T, bodies map[int]string, planLines ...string) graphEnv {
	t.Helper()
	ctx := context.Background()
	tr := fakes.NewTracker(clock.NewManual(time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)))
	ms := tr.AddMilestone("v0.1", "")
	for i := 1; i <= 4; i++ {
		if _, err := tr.CreateIssue(ctx, ports.NewIssue{Title: "issue " + strconv.Itoa(i), Body: bodies[i], MilestoneRef: ms}, "k"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	link(t, tr, "2", "1")
	link(t, tr, "3", "2")
	dir := filepath.Join(t.TempDir(), DefaultConfigDir)
	if _, err := config.Init(dir, "github"); err != nil {
		t.Fatal(err)
	}
	areas := "\nareas:\n  store: [\"internal/store/**\"]\n  core: [\"internal/core/**\"]\n"
	f, err := os.OpenFile(filepath.Join(dir, "kluzo.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(areas); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if planLines != nil {
		if err := os.MkdirAll(filepath.Join(dir, "plans"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plans", "v0.1.yaml"), []byte(strings.Join(planLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return graphEnv{tracker: tr, milestone: ms, dir: dir}
}

// link makes from block to in the tracker.
func link(t *testing.T, tr *fakes.Tracker, to, from string) {
	t.Helper()
	ctx := context.Background()
	deps, err := tr.Dependencies(ctx, to)
	if err != nil {
		t.Fatal(err)
	}
	deps = append(deps, ports.Dependency{FromRef: from, ToRef: to, Kind: contracts.EdgeBlocks})
	if err := tr.SetDependencies(ctx, to, deps); err != nil {
		t.Fatal(err)
	}
}

func (e graphEnv) run(t *testing.T) LoadGraphOutput {
	t.Helper()
	out, err := LoadGraph{Tracker: e.tracker}.Execute(context.Background(), LoadGraphInput{ConfigDir: e.dir, MilestoneRef: e.milestone})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestLoadGraphBuildsTheGraph(t *testing.T) {
	out := newGraphEnv(t, graphPlan...).run(t)
	if len(out.Problems) != 0 {
		t.Fatalf("problems: %v", out.Problems)
	}
	if got, want := out.Graph.Edges, []core.Edge{{From: "1", To: "2", Kind: contracts.EdgeBlocks, Source: core.EdgeSourcePlan}, {From: "2", To: "3", Kind: contracts.EdgeBlocks, Source: core.EdgeSourcePlan}}; !reflect.DeepEqual(got, want) {
		t.Errorf("edges = %v, want %v", got, want)
	}
	if len(out.Graph.Nodes) != 3 {
		t.Errorf("nodes = %v, want 1, 2 and 3 (4 is excluded)", out.Graph.Nodes)
	}
	if got := out.Graph.Nodes["2"].Criteria; len(got) != 2 || got[1] != (core.Criterion{ID: "AC2", Text: "is deterministic"}) {
		t.Errorf("criteria = %v", got)
	}
	// The scheduler picks the head of the critical path, one node at a time.
	if got := out.Graph.NextToDispatch(1); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("next = %v, want [1]", got)
	}
}

// A contract line in the description is an edge of the graph with source
// tracker, without contract_on in the plan; declared in the plan too, it is
// one edge with source plan.
func TestLoadGraphReadsContractEdgesFromTheDescription(t *testing.T) {
	for _, form := range []string{"Contrato: #1", "Contract: #1"} {
		t.Run(form, func(t *testing.T) {
			out := newGraphEnvBodies(t, map[int]string{3: "Ships it.\n" + form}, graphPlan...).run(t)
			if len(out.Problems) != 0 {
				t.Fatalf("problems: %v", out.Problems)
			}
			want := core.Edge{From: "1", To: "3", Kind: contracts.EdgeContract, Source: core.EdgeSourceTracker}
			if !slices.Contains(out.Graph.Edges, want) {
				t.Errorf("edges = %v, want %v among them", out.Graph.Edges, want)
			}
		})
	}
	lines := slices.Insert(slices.Clone(graphPlan), 14, "    contract_on: [1]")
	out := newGraphEnvBodies(t, map[int]string{3: "Contrato: #1"}, lines...).run(t)
	if len(out.Problems) != 0 {
		t.Fatalf("problems: %v", out.Problems)
	}
	var n int
	for _, e := range out.Graph.Edges {
		if e.Kind == contracts.EdgeContract {
			n++
			if e.Source != core.EdgeSourcePlan {
				t.Errorf("edge %v: source %q, want plan", e, e.Source)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d contract edges, want one", n)
	}
}

func TestLoadGraphReportsAContractLineWithoutReference(t *testing.T) {
	out := newGraphEnvBodies(t, map[int]string{3: "Ships it.\nContract: soon"}, graphPlan...).run(t)
	if len(out.Problems) != 1 || out.Problems[0].Line != 12 ||
		!strings.Contains(out.Problems[0].Msg, "#3") || !strings.Contains(out.Problems[0].Msg, "line 2") || !strings.Contains(out.Problems[0].Msg, "Contract: soon") {
		t.Errorf("problems = %v", out.Problems)
	}
}

func TestLoadGraphReportsProblemsWithFileAndLine(t *testing.T) {
	tests := []struct {
		name  string
		plan  func(lines []string) []string
		tweak func(t *testing.T, e graphEnv)
		line  int
		rule  error
	}{
		{"tracker link missing from the plan", nil, func(t *testing.T, e graphEnv) { link(t, e.tracker, "3", "1") }, 12, core.ErrDivergentEdge},
		{"issue forgotten by the plan", func(l []string) []string { return l[:len(l)-2] }, nil, 1, core.ErrNotInPlan},
		{"cycle through the tracker", nil, func(t *testing.T, e graphEnv) { link(t, e.tracker, "1", "3") }, 5, core.ErrCycle},
		{"unknown area", func(l []string) []string { l[5] = "    areas: [stor]"; return l }, nil, 6, errors.New(`area "stor" is not in areas: of kluzo.yaml`)},
		{"override of a missing role", func(l []string) []string {
			l[6] = "    acceptance: [persists]\n    overrides: { ghost: { model: sonnet } }"
			return l
		}, nil, 8, errors.New(`role "ghost" does not exist`)},
		{"override with an unknown key", func(l []string) []string {
			l[6] = "    acceptance: [persists]\n    overrides: { implementer: { fallback: x } }"
			return l
		}, nil, 8, errors.New(`unknown override key "fallback"`)},
		{"override with a model of another harness", func(l []string) []string {
			l[6] = "    acceptance: [persists]\n    overrides: { implementer: { model: gpt-5 } }"
			return l
		}, nil, 8, errors.New(`model "gpt-5" is not valid`)},
		{"no acceptance", func(l []string) []string { l[14] = "    acceptance: []"; return l }, nil, 12, core.ErrNoAcceptance},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := append([]string(nil), graphPlan...)
			if tt.plan != nil {
				lines = tt.plan(lines)
			}
			env := newGraphEnv(t, lines...)
			if tt.tweak != nil {
				tt.tweak(t, env)
			}
			out := env.run(t)
			if len(out.Problems) == 0 {
				t.Fatal("want a problem")
			}
			var found bool
			for _, p := range out.Problems {
				if p.File != filepath.Join(env.dir, "plans", "v0.1.yaml") {
					t.Errorf("problem names file %q", p.File)
				}
				if p.Line == tt.line && strings.Contains(p.Msg, tt.rule.Error()) {
					found = true
				}
			}
			if !found {
				t.Errorf("want %q at line %d, got:\n%v", tt.rule, tt.line, out.Problems)
			}
		})
	}
}

// An edge only in the plan is a warning per edge, not a problem; the approval
// writes it to the tracker (AC1).
func TestLoadGraphWarnsOfPlanOnlyEdges(t *testing.T) {
	lines := append([]string(nil), graphPlan...)
	lines[13] = "    blocks_on: [2, 1]"
	out := newGraphEnv(t, lines...).run(t)
	if len(out.Problems) != 0 {
		t.Fatalf("problems: %v", out.Problems)
	}
	want := []string{"#1 → #3 (blocks) is only in the plan: approving the plan writes it to the tracker"}
	if !slices.Equal(out.Warnings, want) {
		t.Errorf("warnings = %q, want %q", out.Warnings, want)
	}
	if want := []core.Edge{{From: "1", To: "3", Kind: contracts.EdgeBlocks, Source: core.EdgeSourcePlan}}; !slices.Equal(out.PlanOnly, want) {
		t.Errorf("plan-only = %v, want %v", out.PlanOnly, want)
	}
}

func TestLoadGraphPlanFileProblems(t *testing.T) {
	out := newGraphEnv(t).run(t) // no plan file
	if len(out.Problems) != 1 || !strings.Contains(out.Problems[0].Msg, "file not found") || out.Plan != nil {
		t.Errorf("missing plan: %+v", out)
	}
	out = newGraphEnv(t, "version: 1", "plan_version: 1", "milestone: v0.1", "nodes:", "  - issue: one").run(t)
	if len(out.Problems) != 1 || out.Problems[0].Line != 5 {
		t.Errorf("malformed plan: %+v", out.Problems)
	}
}

func TestLoadGraphFailsWhenTheTrackerDoes(t *testing.T) {
	env := newGraphEnv(t, graphPlan...)
	_, err := LoadGraph{Tracker: env.tracker}.Execute(context.Background(), LoadGraphInput{ConfigDir: env.dir, MilestoneRef: "99"})
	if !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// label adds labels to an issue of the labels of issues of the env's tracker.
func (e graphEnv) label(t *testing.T, ref string, labels ...string) {
	t.Helper()
	if err := e.tracker.AddLabels(context.Background(), ref, labels); err != nil {
		t.Fatal(err)
	}
}

func areasPlan(areas1, areas2 string) []string {
	return []string{
		"version: 1", "plan_version: 1", "milestone: v0.1", "nodes:",
		"  - issue: 1", areas1, "    acceptance: [a]",
		"  - issue: 2", areas2, "    blocks_on: [1]", "    acceptance: [b]",
		"  - issue: 3", "    areas: [shared]", "    blocks_on: [2]", "    acceptance: [c]",
		"  - issue: 4", "    excluded: true",
	}
}

// AC1: without areas in the plan, they come from the area/* labels.
func TestLoadGraphTakesAreasFromLabels(t *testing.T) {
	e := newGraphEnv(t, areasPlan("    areas: []", "    areas: []")...)
	e.label(t, "1", "area/store", "area/core", "bug")
	e.label(t, "2", "area/store")
	out := e.run(t)
	if len(out.Problems) != 0 || len(out.Warnings) != 0 {
		t.Fatalf("problems %v warnings %v", out.Problems, out.Warnings)
	}
	if got := out.Graph.Nodes["1"].Areas; !reflect.DeepEqual(got, []string{"core", "store"}) {
		t.Errorf("areas of #1 = %v", got)
	}
	if got := out.Graph.Nodes["2"].Areas; !reflect.DeepEqual(got, []string{"store"}) {
		t.Errorf("areas of #2 = %v", got)
	}
}

// AC1: a label naming an undeclared area is a problem of the plan; shared needs no entry.
func TestLoadGraphReportsLabelsOfUnknownAreas(t *testing.T) {
	e := newGraphEnv(t, areasPlan("    areas: []", "    areas: []")...)
	e.label(t, "1", "area/nope")
	e.label(t, "2", "area/shared")
	out := e.run(t)
	if len(out.Problems) != 1 || !strings.Contains(out.Problems[0].Msg, "area/nope") || !strings.Contains(out.Problems[0].Msg, "#1") {
		t.Fatalf("problems = %v", out.Problems)
	}
}

// AC2: the plan wins over different labels, with one warning per issue; the
// same set in another order is no divergence.
func TestLoadGraphWarnsWhenLabelsDifferFromThePlan(t *testing.T) {
	e := newGraphEnv(t, areasPlan("    areas: [store]", "    areas: [store, core]")...)
	e.label(t, "1", "area/core")
	e.label(t, "2", "area/core", "area/store")
	out := e.run(t)
	if len(out.Problems) != 0 {
		t.Fatalf("problems = %v", out.Problems)
	}
	if got := out.Graph.Nodes["1"].Areas; !reflect.DeepEqual(got, []string{"store"}) {
		t.Errorf("areas of #1 = %v, the plan must win", got)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "#1") {
		t.Errorf("warnings = %v", out.Warnings)
	}
}

// AC2: no area/* label, no warning.
func TestLoadGraphDoesNotWarnWithoutAreaLabels(t *testing.T) {
	e := newGraphEnv(t, areasPlan("    areas: [store]", "    areas: [core]")...)
	e.label(t, "1", "bug")
	if out := e.run(t); len(out.Warnings) != 0 {
		t.Errorf("warnings = %v", out.Warnings)
	}
}

// AC2: a plan that repeats an area is the same set as the label.
func TestLoadGraphDoesNotWarnWhenThePlanRepeatsAnArea(t *testing.T) {
	e := newGraphEnv(t, areasPlan("    areas: [store, store]", "    areas: [core]")...)
	e.label(t, "1", "area/store")
	out := e.run(t)
	if len(out.Problems) != 0 || len(out.Warnings) != 0 {
		t.Errorf("problems %v warnings %v", out.Problems, out.Warnings)
	}
}

// AC3: without labels and without areas, the node is in shared.
func TestLoadGraphDefaultsToShared(t *testing.T) {
	e := newGraphEnv(t, areasPlan("    title: one", "    areas: [core]")...)
	out := e.run(t)
	if len(out.Problems) != 0 {
		t.Fatalf("problems = %v", out.Problems)
	}
	if got := out.Graph.Nodes["1"].Areas; !reflect.DeepEqual(got, []string{core.SharedArea}) {
		t.Errorf("areas of #1 = %v", got)
	}
}
