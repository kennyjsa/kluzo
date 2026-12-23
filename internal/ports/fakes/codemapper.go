package fakes

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/kennyjsa/kluzo/internal/platform/glob"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// CodeTree is what the fake CodeMapper finds in the code at one commit.
type CodeTree struct {
	Symbols []ports.Symbol
	Callers map[string][]ports.Ref // by qualified symbol
	Callees map[string][]ports.Ref
}

// CodeMapper is an in-memory ports.CodeMapper over trees registered by commit.
type CodeMapper struct {
	mu      sync.Mutex
	trees   map[string]CodeTree
	tip     string
	built   bool
	updates []string
}

var _ ports.CodeMapper = (*CodeMapper)(nil)

// NewCodeMapper returns a fake that knows the given trees by commit.
func NewCodeMapper(trees map[string]CodeTree) *CodeMapper {
	return &CodeMapper{trees: trees}
}

// Add registers the tree of a commit.
func (m *CodeMapper) Add(tip string, t CodeTree) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.trees == nil {
		m.trees = map[string]CodeTree{}
	}
	m.trees[tip] = t
}

// Updates returns the tips Update was called with, in order.
func (m *CodeMapper) Updates() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.updates)
}

// Tip returns the commit the index reflects; empty before the first Update.
func (m *CodeMapper) Tip() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tip
}

// tree returns the indexed tree, or ErrIndexBuilding.
func (m *CodeMapper) tree() (CodeTree, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.built {
		return CodeTree{}, ports.ErrIndexBuilding
	}
	return m.trees[m.tip], nil
}

// Update implements ports.CodeMapper.
func (m *CodeMapper) Update(_ context.Context, tip string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.trees[tip]; !ok {
		return fmt.Errorf("commit %s: %w", tip, ports.ErrNotFound)
	}
	m.updates = append(m.updates, tip)
	m.tip, m.built = tip, true
	return nil
}

// Find implements ports.CodeMapper.
func (m *CodeMapper) Find(_ context.Context, q ports.FindQuery) ([]ports.Symbol, error) {
	t, err := m.tree()
	if err != nil {
		return nil, err
	}
	var out []ports.Symbol
	for _, s := range t.Symbols {
		if strings.Contains(s.Symbol, q.Query) && (q.Kind == "" || s.Kind == q.Kind) {
			out = append(out, s)
		}
	}
	return out, nil
}

// Refs implements ports.CodeMapper.
func (m *CodeMapper) Refs(_ context.Context, q ports.RefsQuery) ([]ports.Ref, error) {
	t, err := m.tree()
	if err != nil {
		return nil, err
	}
	switch q.Direction {
	case ports.RefsCallers:
		return slices.Clone(t.Callers[q.Symbol]), nil
	case ports.RefsCallees:
		return slices.Clone(t.Callees[q.Symbol]), nil
	}
	return nil, fmt.Errorf("direction %q: %w", q.Direction, ports.ErrInvalid)
}

// Map implements ports.CodeMapper: one line per symbol under the paths, whole
// lines only, within the budget.
func (m *CodeMapper) Map(_ context.Context, q ports.MapQuery) (string, error) {
	t, err := m.tree()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, s := range t.Symbols {
		if len(q.Paths) > 0 && !slices.ContainsFunc(q.Paths, func(g string) bool { return glob.Match(g, s.Path) }) {
			continue
		}
		line := fmt.Sprintf("%s:%d %s %s\n", s.Path, s.Line, s.Kind, s.Symbol)
		if q.MaxTokens > 0 && b.Len()+len(line) > q.MaxTokens*4 {
			break
		}
		b.WriteString(line)
	}
	return b.String(), nil
}
