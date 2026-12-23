package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/store"
)

var updateEvalGolden = flag.Bool("update-eval-golden", false, "rewrite testdata/eval.golden.json")

func evalFixtureSet() EvalSet {
	return EvalSet{Name: "code-map", Base: "abc", Adapter: "lsp", Nodes: []EvalSetNode{
		{Issue: "77", Title: "Node n1"}, {Issue: "79", Title: "Node n2"}, {Issue: "64", Title: "Node n3"}, {Issue: "92", Title: "Node n4"},
	}}
}

// indexedSnapshot is the baseline fixture with the node n1 delivered in fewer
// turns, as an arm with the index would.
func indexedSnapshot() store.Snapshot {
	s := reportSnapshot()
	s.Nodes[0].State = "integrated"
	s.Sessions = []store.SessionRow{
		{ID: "ss_a", NodeID: "n1", Role: "implementer", Model: "m1", Attempt: 1, CostUSDMicros: 400_000, Tokens: contracts.Tokens{Input: 50, Output: 20, CacheRead: 300, CacheCreation: 50}, Turns: 4},
	}
	return s
}

// AC2: the comparison per node and in total, from recorded journals, is stable.
func TestEvalCompareGolden(t *testing.T) {
	base, err := buildReport("eval-code-map-baseline", reportSnapshot(), reportJournal())
	if err != nil {
		t.Fatal(err)
	}
	idx, err := buildReport("eval-code-map-indexed", indexedSnapshot(), reportJournal())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(CompareArms(evalFixtureSet(), base, idx), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	golden := filepath.Join("testdata", "eval.golden.json")
	if *updateEvalGolden {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("eval:\n%s\nwant:\n%s", got, want)
	}
}

func writeSet(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "set.yaml")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// AC1, AC3: a set declares a base, the adapter of the indexed arm and at
// least four nodes.
func TestLoadEvalSet(t *testing.T) {
	nodes := "nodes:\n  - {issue: '1', title: A}\n  - {issue: '2', title: B}\n  - {issue: '3', title: C}\n  - {issue: '4', title: D}\n"
	s, err := LoadEvalSet(writeSet(t, "name: code-map\nbase: abc\nadapter: lsp\n"+nodes))
	if err != nil {
		t.Fatal(err)
	}
	if s.Milestone(ArmIndexed) != "eval-code-map-indexed" || s.armAdapter(ArmBaseline) != "none" || s.armAdapter(ArmIndexed) != "lsp" {
		t.Errorf("arms: %+v", s)
	}
	for name, text := range map[string]string{
		"few nodes":     "name: x\nbase: abc\nadapter: lsp\nnodes:\n  - {issue: '1', title: A}\n",
		"no base":       "name: x\nadapter: lsp\n" + nodes,
		"no adapter":    "name: x\nbase: abc\nadapter: none\n" + nodes,
		"bad name":      "name: a/b\nbase: abc\nadapter: lsp\n" + nodes,
		"repeated":      "name: x\nbase: abc\nadapter: lsp\nnodes:\n  - {issue: '1', title: A}\n  - {issue: '2', title: A}\n  - {issue: '3', title: C}\n  - {issue: '4', title: D}\n",
		"unknown field": "name: x\nbase: abc\nadapter: lsp\nbogus: 1\n" + nodes,
	} {
		if _, err := LoadEvalSet(writeSet(t, text)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// AC1: each arm gets its own code_map.adapter, a missing one is added.
func TestSetAdapter(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"replaced": {"version: 1\ncode_map:\n  adapter: lsp\n  exclude: [a]\n", "adapter: none"},
		"added":    {"version: 1\n", "adapter: none"},
	} {
		path := filepath.Join(t.TempDir(), "kluzo.yaml")
		if err := os.WriteFile(path, []byte(tc.in), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := setAdapter(path, "none"); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(path)
		if !strings.Contains(string(got), tc.want) || strings.Contains(string(got), "lsp") || !strings.Contains(string(got), "version: 1") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// AC1: a workspace missing for an arm is reported, not compared.
func TestEvalWithoutWorkspaces(t *testing.T) {
	cfg := t.TempDir()
	set := writeSet(t, "name: x\nbase: abc\nadapter: lsp\nnodes:\n  - {issue: '1', title: A}\n  - {issue: '2', title: B}\n  - {issue: '3', title: C}\n  - {issue: '4', title: D}\n")
	_, err := Eval{}.Execute(context.Background(), EvalInput{ConfigDir: filepath.Join(cfg, ".kluzo"), Set: set, Out: filepath.Join(cfg, "out")})
	if err == nil || !strings.Contains(err.Error(), "arm baseline") {
		t.Errorf("err = %v", err)
	}
}
