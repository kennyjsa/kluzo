package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// planDir writes the lines as .kluzo/plans/v2.0.yaml and returns the .kluzo dir.
func planDir(t *testing.T, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, PlansDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(PlanPath(dir, "v2.0"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadPlanReadsTheExample(t *testing.T) {
	p, err := LoadPlan(filepath.Join("testdata", "valid"), "v2.0")
	if err != nil {
		t.Fatal(err)
	}
	if p.Milestone != "v2.0" || p.PlanVersion != 3 || p.ApprovedBy != "kennyjsa" || p.Budget.USD != 38 || len(p.Nodes) != 5 {
		t.Errorf("plan = %+v", p)
	}
	if want := time.Date(2026, 11, 5, 14, 2, 11, 0, time.UTC); !p.ApprovedAt.Equal(want) {
		t.Errorf("approved_at = %v, want %v", p.ApprovedAt, want)
	}
	n := p.Nodes[2]
	if n.Issue != 42 || len(n.BlocksOn) != 1 || n.BlocksOn[0] != 41 || len(n.Acceptance) != 2 || n.Budget.USD != 6 || n.Overrides["implementer"]["effort"] != "high" {
		t.Errorf("node 42 = %+v", n)
	}
	if !p.Nodes[4].Excluded || p.Nodes[1].PublishesContract != "openapi/agenda.yaml" || p.Nodes[3].ContractOn[0] != 43 {
		t.Errorf("nodes = %+v", p.Nodes)
	}
	if got := p.NodeLine(42); got != 23 {
		t.Errorf("NodeLine(42) = %d, want 23", got)
	}
	if got := p.NodeLine(999); got != 1 {
		t.Errorf("NodeLine of an unknown issue = %d, want 1", got)
	}
	if p.MilestoneLine() != 3 || !strings.HasSuffix(p.File(), "v2.0.yaml") {
		t.Errorf("milestone line %d, file %s", p.MilestoneLine(), p.File())
	}
}

func TestLoadPlanErrors(t *testing.T) {
	ok := []string{"version: 1", "plan_version: 1", "milestone: v2.0"} // lines 1-3
	node := func(extra ...string) []string {
		return append([]string{"nodes:", "  - issue: 41", "    areas: [a]", "    acceptance: [x]"}, extra...)
	}
	cat := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	tests := []struct {
		name  string
		lines []string
		want  []want
	}{
		{"unknown field", cat(ok, node("    areaz: [b]")), []want{{"plans/v2.0.yaml", 8, "", `unknown field "areaz"`}}},
		{"bad version and milestone", []string{"version: 2", "plan_version: 0", "milestone: v3.0", "nodes:", "  - issue: 41"}, []want{
			{"plans/v2.0.yaml", 1, "version", "unsupported plan version 2"},
			{"plans/v2.0.yaml", 2, "plan_version", "at least 1"},
			{"plans/v2.0.yaml", 3, "milestone", `is "v3.0" but the file is the plan of "v2.0"`},
		}},
		{"base is the milestone", cat(ok[:3:3], []string{"base: v2.0"}, node()), []want{{"plans/v2.0.yaml", 4, "base", "milestone itself"}}},
		{"base cannot name a milestone", cat(ok[:3:3], []string{"base: a/b"}, node()), []want{{"plans/v2.0.yaml", 4, "base", "cannot name a milestone"}}},
		{"a base is fine", cat(ok[:3:3], []string{"base: v1.9"}, node()), nil},
		{"no nodes", append(ok[:3:3], "nodes: []"), []want{{"plans/v2.0.yaml", 4, "nodes", "at least one node"}}},
		{"duplicate issue", cat(ok, node("  - issue: 41")), []want{{"plans/v2.0.yaml", 8, "nodes[1].issue", "duplicate issue #41 (first at nodes[0])"}}},
		{"node without issue number", cat(ok, []string{"nodes:", "  - title: x"}), []want{{"plans/v2.0.yaml", 5, "nodes[0].issue", "required"}}},
		{"blank entries", cat(ok, node("    subtasks: ['']", "    blocks_on: [0]")), []want{
			{"plans/v2.0.yaml", 8, "nodes[0].subtasks[0]", "must not be empty"},
			{"plans/v2.0.yaml", 9, "nodes[0].blocks_on[0]", "issue number"},
		}},
		{"blank acceptance criterion", cat(ok, []string{"nodes:", "  - issue: 41", "    acceptance: ['  ']"}), []want{{"plans/v2.0.yaml", 6, "nodes[0].acceptance[0]", "must not be empty"}}},
		{"contract path outside the repository", cat(ok, node("    publishes_contract: ../x.yaml")), []want{{"plans/v2.0.yaml", 8, "nodes[0].publishes_contract", "clean path relative"}}},
		{"negative budgets", cat(ok, []string{"budget: { usd: -1 }"}, node("    budget: { usd: -2 }")), []want{
			{"plans/v2.0.yaml", 4, "budget.usd", "negative"},
			{"plans/v2.0.yaml", 9, "nodes[0].budget", "negative"},
		}},
		{"negative node target", cat(ok, []string{"budget: { node_target_usd: -0.5 }"}, node("    title: x")), []want{{"plans/v2.0.yaml", 4, "budget.node_target_usd", "negative"}}},
		{"excluded node is only a marker", cat(ok, []string{"nodes:", "  - issue: 41", "    excluded: true", "    acceptance: ['']"}), nil},
		{"wrong type", cat(ok, []string{"nodes:", "  - issue: forty"}), []want{{"plans/v2.0.yaml", 5, "", "cannot unmarshal"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := planDir(t, tt.lines...)
			_, err := LoadPlan(dir, "v2.0")
			assertErrors(t, dir, err, tt.want)
		})
	}
}

func TestLoadPlanFileProblems(t *testing.T) {
	dir := t.TempDir()
	_, err := LoadPlan(dir, "v2.0")
	assertErrors(t, dir, err, []want{{"plans/v2.0.yaml", 0, "", "file not found"}})
	for _, name := range []string{"", "../kluzo", "a/b", ".."} {
		if _, err := LoadPlan(dir, name); err == nil || !strings.Contains(err.Error(), "cannot name a plan file") {
			t.Errorf("LoadPlan(%q) err = %v, want a refusal", name, err)
		}
	}
}

func TestPlanCheckProject(t *testing.T) {
	proj, err := Load(filepath.Join("testdata", "valid"))
	if err != nil {
		t.Fatal(err)
	}
	// The example plan uses areas the example kluzo.yaml does not declare.
	plan := func(lines ...string) *Plan {
		t.Helper()
		head := []string{"version: 1", "plan_version: 1", "milestone: v2.0", "nodes:", "  - issue: 41", "    acceptance: [x]"}
		p, err := LoadPlan(planDir(t, append(head, lines...)...), "v2.0")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	tests := []struct {
		name  string
		lines []string
		want  string // substring of the first error; empty means none
		line  int
	}{
		{"declared and shared areas", []string{"    areas: [agenda, shared]"}, "", 0},
		{"unknown area", []string{"    areas: [agenda, billing]"}, `area "billing" is not in areas: of kluzo.yaml`, 7},
		{"valid overrides", []string{"    areas: [agenda]", "    overrides: { implementer: { model: sonnet, effort: high, harness: claude-code } }"}, "", 0},
		{"missing role", []string{"    areas: [agenda]", "    overrides: { ghost: { model: sonnet } }"}, `role "ghost" does not exist in roles/`, 8},
		{"key outside the accepted four", []string{"    areas: [agenda]", "    overrides: { implementer: { subagents: haiku } }"}, `unknown override key "subagents"`, 8},
		{"invalid effort", []string{"    areas: [agenda]", "    overrides: { implementer: { effort: max } }"}, `unknown effort "max"`, 8},
		{"model of the wrong harness", []string{"    areas: [agenda]", "    overrides: { implementer: { harness: opencode } }"}, "is not valid for opencode", 8},
		{"advisor is refused by claude-code", []string{"    areas: [agenda]", "    overrides: { implementer: { model: opus, advisor: haiku } }"}, "not supported by the claude-code adapter yet", 8},
		{"empty value", []string{"    areas: [agenda]", "    overrides: { implementer: { model: '' } }"}, "must not be empty", 8},
		{"excluded node is not checked", []string{"    areas: [nowhere]", "    excluded: true"}, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := plan(tt.lines...).CheckProject(proj)
			if tt.want == "" {
				if len(errs) != 0 {
					t.Fatalf("errors = %v", errs)
				}
				return
			}
			// Switching harness also breaks the role's advisor and subagents: the first error is the one asked for.
			if len(errs) == 0 || !strings.Contains(errs[0].Msg, tt.want) || errs[0].Line != tt.line {
				t.Errorf("errors = %v, want %q at line %d", errs, tt.want, tt.line)
			}
		})
	}
}

// The approval stamps who and when into the committed plan; the rest of the
// file stays as written, and the stamped plan loads with those values (Q64).
func TestStampPlan(t *testing.T) {
	at := time.Date(2026, 11, 9, 14, 2, 11, 500_000_000, time.FixedZone("BRT", -3*3600))
	written := []string{"# hand-written", "version: 1", "plan_version: 1", "milestone: v2.0", "approved_by: someone", "nodes:", "  - issue: 1", "    acceptance: [x] # kept"}
	got := string(StampPlan([]byte(strings.Join(written, "\n")+"\n"), `ke"nny`, at))
	want := strings.Join([]string{"# hand-written", "version: 1", "plan_version: 1", "milestone: v2.0", `approved_by: "ke\"nny"`, "approved_at: 2026-11-09T17:02:11.500Z", "nodes:", "  - issue: 1", "    acceptance: [x] # kept"}, "\n") + "\n"
	if got != want {
		t.Fatalf("stamped =\n%s\nwant\n%s", got, want)
	}
	dir := planDir(t, strings.Split(strings.TrimSuffix(got, "\n"), "\n")...)
	p, err := LoadPlan(dir, "v2.0")
	if err != nil {
		t.Fatal(err)
	}
	if p.ApprovedBy != `ke"nny` || !p.ApprovedAt.Equal(at) {
		t.Errorf("loaded approved_by %q approved_at %v", p.ApprovedBy, p.ApprovedAt)
	}
	if again := string(StampPlan([]byte(got), `ke"nny`, at)); again != got {
		t.Errorf("stamping twice changed the plan:\n%s", again)
	}
	if top := string(StampPlan([]byte("version: 1"), "k", at)); !strings.HasPrefix(top, "approved_by: \"k\"\napproved_at: ") || !strings.HasSuffix(top, "version: 1") {
		t.Errorf("without a milestone key = %q", top)
	}
}
