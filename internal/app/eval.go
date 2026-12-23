package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/goccy/go-yaml"

	"github.com/kennyjsa/kluzo/internal/gitops"
)

// Arms of the A/B of the code map (ADR 0021): the same nodes run without the
// index and with it.
const (
	ArmBaseline = "baseline"
	ArmIndexed  = "indexed"
)

// EvalArms are the arms in the order they are compared.
var EvalArms = []string{ArmBaseline, ArmIndexed}

// evalMinNodes is the fewest reference nodes a set may have (ADR 0021).
const evalMinNodes = 4

// EvalSet is a declared set of reference nodes: real nodes already delivered,
// to be redone from Base with and without code_map.adapter
// (docs/research/eval/). The redone nodes live in one milestone per arm,
// named Milestone(arm), whose issues copy the reference ones with the same
// title.
type EvalSet struct {
	Name string `yaml:"name"`
	// Base is the commit both arms start from.
	Base string `yaml:"base"`
	// Adapter is the code_map.adapter of the indexed arm; the baseline has none.
	Adapter string        `yaml:"adapter"`
	Nodes   []EvalSetNode `yaml:"nodes"`
}

// EvalSetNode is one reference node: the delivered issue and its title, which
// matches the redone nodes of both arms.
type EvalSetNode struct {
	Issue string `yaml:"issue"`
	Title string `yaml:"title"`
}

var evalName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// LoadEvalSet reads and checks a set. Problems wrap ErrInvalid.
func LoadEvalSet(path string) (EvalSet, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return EvalSet{}, err
	}
	var s EvalSet
	if err := yaml.UnmarshalWithOptions(data, &s, yaml.Strict()); err != nil {
		return EvalSet{}, fmt.Errorf("%w: %s: %w", ErrInvalid, path, err)
	}
	var problems []error
	add := func(format string, a ...any) {
		problems = append(problems, fmt.Errorf("%s: "+format, append([]any{path}, a...)...))
	}
	if !evalName.MatchString(s.Name) {
		add("name %q is not a name for a directory and a milestone", s.Name)
	}
	if s.Base == "" {
		add("base is required: the commit both arms start from")
	}
	if s.Adapter == "" || s.Adapter == "none" {
		add("adapter must be the code_map.adapter of the indexed arm (cartog or lsp)")
	}
	if len(s.Nodes) < evalMinNodes {
		add("%d nodes; the set needs at least %d real nodes already delivered (ADR 0021)", len(s.Nodes), evalMinNodes)
	}
	seen := map[string]bool{}
	for i, n := range s.Nodes {
		if n.Issue == "" || n.Title == "" {
			add("nodes[%d] needs issue and title", i)
		}
		if seen[n.Title] {
			add("nodes[%d]: title %q is repeated; it matches the nodes of the two arms", i, n.Title)
		}
		seen[n.Title] = true
	}
	if len(problems) > 0 {
		return EvalSet{}, fmt.Errorf("%w: %w", ErrInvalid, errors.Join(problems...))
	}
	return s, nil
}

// Milestone is the title of the milestone of an arm.
func (s EvalSet) Milestone(arm string) string { return "eval-" + s.Name + "-" + arm }

// armAdapter is the code_map.adapter of an arm.
func (s EvalSet) armAdapter(arm string) string {
	if arm == ArmIndexed {
		return s.Adapter
	}
	return "none"
}

// Eval runs the A/B of the code map: Prepare lays out one checkout of Base
// per arm, each with its code_map.adapter, to plan and run as separate
// workspaces; without Prepare it compares the workspaces that ran.
type Eval struct{ Host Host }

// EvalInput names the project, the set and where the arms live.
type EvalInput struct {
	ConfigDir string // the .kluzo of the project; its parent is the repository
	Set       string // the file of the set
	// Out holds one checkout per arm, <Out>/<arm>.
	Out     string
	Prepare bool
}

// EvalArmDir is a prepared arm.
type EvalArmDir struct {
	Arm       string `json:"arm"`
	Dir       string `json:"dir"`
	Milestone string `json:"milestone"`
	Adapter   string `json:"adapter"`
}

// EvalOutput is the preparation or the comparison.
type EvalOutput struct {
	Set        string       `json:"set"`
	Prepared   []EvalArmDir `json:"prepared,omitempty"`
	Comparison *EvalCompare `json:"comparison,omitempty"`
}

// Execute prepares the arms or compares them.
func (u Eval) Execute(ctx context.Context, in EvalInput) (EvalOutput, error) {
	set, err := LoadEvalSet(in.Set)
	if err != nil {
		return EvalOutput{}, err
	}
	out := EvalOutput{Set: set.Name}
	if in.Prepare {
		out.Prepared, err = u.prepare(ctx, set, in)
		return out, err
	}
	reports := map[string]ReportOutput{}
	for _, arm := range EvalArms {
		r, err := Report(u).Execute(ctx, ReportInput{ConfigDir: filepath.Join(in.Out, arm, DefaultConfigDir), Milestone: set.Milestone(arm)})
		if err != nil {
			return out, fmt.Errorf("arm %s: %w", arm, err)
		}
		reports[arm] = r
	}
	c := CompareArms(set, reports[ArmBaseline], reports[ArmIndexed])
	out.Comparison = &c
	return out, nil
}

func (u Eval) prepare(ctx context.Context, set EvalSet, in EvalInput) ([]EvalArmDir, error) {
	repo, err := filepath.Abs(filepath.Dir(in.ConfigDir))
	if err != nil {
		return nil, err
	}
	git := gitops.New(gitops.Config{ParentEnv: u.Host.fill().Env})
	var dirs []EvalArmDir
	for _, arm := range EvalArms {
		dir, err := filepath.Abs(filepath.Join(in.Out, arm))
		if err != nil {
			return nil, err
		}
		if err := git.Checkout(ctx, repo, dir, set.Base); err != nil {
			return nil, fmt.Errorf("arm %s: check out %s: %w", arm, set.Base, err)
		}
		if err := setAdapter(filepath.Join(dir, DefaultConfigDir, "kluzo.yaml"), set.armAdapter(arm)); err != nil {
			return nil, fmt.Errorf("arm %s: %w", arm, err)
		}
		dirs = append(dirs, EvalArmDir{Arm: arm, Dir: dir, Milestone: set.Milestone(arm), Adapter: set.armAdapter(arm)})
	}
	return dirs, nil
}

// setAdapter sets code_map.adapter in the kluzo.yaml at path.
func setAdapter(path, adapter string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.MapSlice
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	i := slices.IndexFunc(doc, func(it yaml.MapItem) bool { return it.Key == "code_map" })
	if i < 0 {
		doc = append(doc, yaml.MapItem{Key: "code_map", Value: yaml.MapSlice{}})
		i = len(doc) - 1
	}
	cm, _ := doc[i].Value.(yaml.MapSlice)
	j := slices.IndexFunc(cm, func(it yaml.MapItem) bool { return it.Key == "adapter" })
	if j < 0 {
		cm = append(cm, yaml.MapItem{Key: "adapter", Value: adapter})
	} else {
		cm[j].Value = adapter
	}
	doc[i].Value = cm
	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

// EvalMetrics is what one arm spent on a node, from the journal.
type EvalMetrics struct {
	CostUSD         float64 `json:"cost_usd"`
	Turns           int64   `json:"turns"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	ToolCalls       int     `json:"tool_calls"`
	Seconds         int64   `json:"seconds"`
	// Passed is true when the node went through the review and was integrated.
	Passed bool `json:"passed"`
}

// EvalNodeResult compares one reference node; an arm is nil when its
// workspace has no node with the title.
type EvalNodeResult struct {
	Issue    string       `json:"issue"`
	Title    string       `json:"title"`
	Baseline *EvalMetrics `json:"baseline"`
	Indexed  *EvalMetrics `json:"indexed"`
}

// EvalTotal sums an arm over the nodes it has; PassedNodes counts the nodes
// that passed.
type EvalTotal struct {
	EvalMetrics
	Nodes       int `json:"nodes"`
	PassedNodes int `json:"passed_nodes"`
}

// EvalCompare is the A/B per node and in total.
type EvalCompare struct {
	Nodes         []EvalNodeResult `json:"nodes"`
	BaselineTotal EvalTotal        `json:"baseline_total"`
	IndexedTotal  EvalTotal        `json:"indexed_total"`
}

// CompareArms lines the nodes of the two reports up by the titles of the set.
func CompareArms(set EvalSet, baseline, indexed ReportOutput) EvalCompare {
	c := EvalCompare{Nodes: []EvalNodeResult{}}
	for _, n := range set.Nodes {
		r := EvalNodeResult{Issue: n.Issue, Title: n.Title, Baseline: armMetrics(baseline, n.Title), Indexed: armMetrics(indexed, n.Title)}
		c.BaselineTotal.add(r.Baseline)
		c.IndexedTotal.add(r.Indexed)
		c.Nodes = append(c.Nodes, r)
	}
	return c
}

func (t *EvalTotal) add(m *EvalMetrics) {
	if m == nil {
		return
	}
	t.Nodes++
	t.CostUSD += m.CostUSD
	t.Turns += m.Turns
	t.CacheReadTokens += m.CacheReadTokens
	t.ToolCalls += m.ToolCalls
	t.Seconds += m.Seconds
	if m.Passed {
		t.PassedNodes++
	}
}

// armMetrics reads the node of the report with this title; nil without one.
func armMetrics(r ReportOutput, title string) *EvalMetrics {
	i := slices.IndexFunc(r.Nodes, func(n ReportNode) bool { return n.Title == title })
	if i < 0 {
		return nil
	}
	n := r.Nodes[i]
	m := &EvalMetrics{CostUSD: n.Cost.CostUSD, Turns: n.Turns, ToolCalls: n.ToolCalls, Passed: n.State == "integrated"}
	if n.Cost.Tokens != nil {
		m.CacheReadTokens = n.Cost.Tokens.CacheRead
	}
	for _, t := range n.Time {
		m.Seconds += t.Seconds
	}
	return m
}
