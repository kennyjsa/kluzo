// Package lsp is the CodeMapper adapter for Go that wraps gopls, the language
// server of the Go team (ADR 0021): every answer comes from its analysis of
// the code, never from generated text. The adapter keeps a snapshot of the
// code at the indexed commit, one gopls over it, and the symbols of each file.
package lsp

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/kennyjsa/kluzo/internal/platform/exec"
	"github.com/kennyjsa/kluzo/internal/platform/glob"
	"github.com/kennyjsa/kluzo/internal/platform/version"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// PinnedVersion is the gopls the adapter is tested with, and the one the
// runner image installs (docs/development.md). v0.21.1 is the last that builds
// with the Go toolchain of the repository.
const PinnedVersion = "0.21.1"

// Bin is the name of the gopls binary.
const Bin = "gopls"

// Config configures the Mapper.
type Config struct {
	Repo    string   // the git repository to index
	Dir     string   // where the snapshot of the code lives; created if missing
	Env     []string // the complete environment of git and gopls
	Exclude []string // globs of paths left out of the map
}

// Mapper is a ports.CodeMapper over gopls.
type Mapper struct {
	cfg Config
	mu  sync.RWMutex // held for writing while Update runs
	cli *client
	tip string
	// files holds the symbols of each indexed Go file, by path.
	files map[string][]entry
}

var _ ports.CodeMapper = (*Mapper)(nil)

// entry is a symbol with the position of its name, for the queries to gopls.
type entry struct {
	ports.Symbol
	col int
}

// New returns a Mapper with nothing indexed.
func New(cfg Config) *Mapper { return &Mapper{cfg: cfg, files: map[string][]entry{}} }

// Version runs `gopls version` and returns the version it prints.
func Version(ctx context.Context, env []string) (string, error) {
	out, err := exec.Run(ctx, exec.Spec{Bin: Bin, Args: []string{"version"}, Env: env})
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", fmt.Errorf("%s is not installed", Bin)
		}
		return "", err
	}
	v := version.Find(out.Stdout)
	if out.Status.Code != 0 || v == "" {
		return "", fmt.Errorf("%s version: exit %d: %s", Bin, out.Status.Code, out.Stderr)
	}
	return v, nil
}

// Close stops gopls.
func (m *Mapper) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cli != nil {
		m.cli.close()
		m.cli = nil
	}
}

// Update implements ports.CodeMapper.
func (m *Mapper) Update(ctx context.Context, tip string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sha, err := m.resolve(ctx, tip)
	if err != nil {
		return err
	}
	if sha == m.tip {
		return nil
	}
	var written, removed []string
	if m.tip == "" {
		if err := os.MkdirAll(m.cfg.Dir, 0o755); err != nil {
			return err
		}
		if written, err = m.extract(ctx, sha); err != nil {
			return err
		}
		if m.cli, err = m.startServer(ctx); err != nil {
			return err
		}
	} else {
		if written, removed, err = m.changes(ctx, m.tip, sha); err != nil {
			return err
		}
		if err := m.cli.notify("workspace/didChangeWatchedFiles", map[string]any{"changes": watched(m.cfg.Dir, written, removed)}); err != nil {
			return err
		}
	}
	for _, p := range removed {
		delete(m.files, p)
	}
	for _, p := range written {
		if !m.indexed(p) {
			continue
		}
		syms, err := m.symbols(ctx, p)
		if err != nil {
			return fmt.Errorf("symbols of %s: %w", p, err)
		}
		m.files[p] = syms
	}
	m.tip = sha
	return nil
}

// indexed reports whether the path is a Go file that is not excluded.
func (m *Mapper) indexed(p string) bool {
	return strings.HasSuffix(p, ".go") && !slices.ContainsFunc(m.cfg.Exclude, func(g string) bool { return glob.Match(g, p) })
}

func (m *Mapper) startServer(ctx context.Context) (*client, error) {
	c, err := startClient(exec.Spec{Bin: Bin, Args: []string{"serve"}, Dir: m.cfg.Dir, Env: m.cfg.Env})
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("%s is not installed", Bin)
		}
		return nil, err
	}
	err = c.call(ctx, "initialize", map[string]any{
		"processId":    nil,
		"rootUri":      uri(m.cfg.Dir, ""),
		"capabilities": map[string]any{"textDocument": map[string]any{"documentSymbol": map[string]any{"hierarchicalDocumentSymbolSupport": true}}},
	}, nil)
	if err == nil {
		err = c.notify("initialized", map[string]any{})
	}
	if err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

// ready locks the index for reading, or fails with ports.ErrIndexBuilding when
// nothing is built or Update is running.
func (m *Mapper) ready() (unlock func(), err error) {
	if !m.mu.TryRLock() {
		return nil, ports.ErrIndexBuilding
	}
	if m.tip == "" {
		m.mu.RUnlock()
		return nil, ports.ErrIndexBuilding
	}
	return m.mu.RUnlock, nil
}

// sorted returns every indexed symbol by path and line.
func (m *Mapper) sorted() []entry {
	var all []entry
	for _, p := range slices.Sorted(maps.Keys(m.files)) {
		all = append(all, m.files[p]...)
	}
	return all
}

// Find implements ports.CodeMapper.
func (m *Mapper) Find(_ context.Context, q ports.FindQuery) ([]ports.Symbol, error) {
	unlock, err := m.ready()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var out []ports.Symbol
	for _, e := range m.sorted() {
		if strings.Contains(e.Symbol.Symbol, q.Query) && (q.Kind == "" || e.Kind == q.Kind) {
			out = append(out, e.Symbol)
		}
	}
	return out, nil
}

// Map implements ports.CodeMapper. Files come by the number of symbols they
// define, the most, and then the path: the files with more definitions are
// the ones the others lean on.
func (m *Mapper) Map(_ context.Context, q ports.MapQuery) (string, error) {
	unlock, err := m.ready()
	if err != nil {
		return "", err
	}
	defer unlock()
	var paths []string
	for p := range m.files {
		if len(q.Paths) == 0 || slices.ContainsFunc(q.Paths, func(g string) bool { return glob.Match(g, p) }) {
			paths = append(paths, p)
		}
	}
	slices.SortFunc(paths, func(a, b string) int {
		if d := len(m.files[b]) - len(m.files[a]); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	var sb strings.Builder
	for _, p := range paths {
		block := p + "\n"
		for _, e := range m.files[p] {
			block += "  " + e.Signature + "\n"
		}
		if q.MaxTokens > 0 && sb.Len()+len(block) > q.MaxTokens*4 {
			break
		}
		sb.WriteString(block)
	}
	return sb.String(), nil
}

// Refs implements ports.CodeMapper.
func (m *Mapper) Refs(ctx context.Context, q ports.RefsQuery) ([]ports.Ref, error) {
	unlock, err := m.ready()
	if err != nil {
		return nil, err
	}
	defer unlock()
	method := map[string]string{ports.RefsCallers: "callHierarchy/incomingCalls", ports.RefsCallees: "callHierarchy/outgoingCalls"}[q.Direction]
	if method == "" {
		return nil, fmt.Errorf("direction %q: %w", q.Direction, ports.ErrInvalid)
	}
	var out []ports.Ref
	for _, e := range m.sorted() {
		if e.Symbol.Symbol != q.Symbol {
			continue
		}
		var items []callItem
		err := m.cli.call(ctx, "textDocument/prepareCallHierarchy", map[string]any{
			"textDocument": map[string]any{"uri": uri(m.cfg.Dir, e.Path)},
			"position":     map[string]any{"line": e.Line - 1, "character": e.col},
		}, &items)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			var calls []call
			if err := m.cli.call(ctx, method, map[string]any{"item": it}, &calls); err != nil {
				return nil, err
			}
			for _, c := range calls {
				out = append(out, m.refs(c, q.Direction)...)
			}
		}
	}
	slices.SortFunc(out, func(a, b ports.Ref) int {
		return strings.Compare(fmt.Sprintf("%s\x00%08d\x00%s", a.Path, a.Line, a.Symbol), fmt.Sprintf("%s\x00%08d\x00%s", b.Path, b.Line, b.Symbol))
	})
	return slices.Compact(out), nil
}

// refs turns one call of the call hierarchy into refs: a call site for each
// caller, the definition for a callee.
func (m *Mapper) refs(c call, direction string) []ports.Ref {
	if direction == ports.RefsCallees {
		return []ports.Ref{m.ref(c.To, c.To.SelectionRange.Start.Line)}
	}
	var out []ports.Ref
	for _, r := range c.FromRanges {
		out = append(out, m.ref(c.From, r.Start.Line))
	}
	return out
}

// ref names an item of the call hierarchy as the index does when it knows the
// definition, and by its package and name otherwise (the standard library).
func (m *Mapper) ref(it callItem, line int) ports.Ref {
	p := m.rel(it.URI)
	for _, e := range m.files[p] {
		if e.Line == it.SelectionRange.Start.Line+1 {
			return ports.Ref{Symbol: e.Symbol.Symbol, Path: p, Line: line + 1}
		}
	}
	return ports.Ref{Symbol: path.Base(it.Detail) + "." + it.Name, Path: p, Line: line + 1}
}

// rel returns the path of a file URI under the snapshot, or the path of the
// file when it lies outside.
func (m *Mapper) rel(u string) string {
	parsed, err := url.Parse(u)
	if err != nil {
		return u
	}
	if r, err := filepath.Rel(m.cfg.Dir, parsed.Path); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return parsed.Path
}

func uri(dir, rel string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(dir, rel))}).String()
}

// watched are the file events for gopls: 1 created, 2 changed, 3 deleted.
func watched(dir string, written, removed []string) []map[string]any {
	var out []map[string]any
	for _, p := range written {
		out = append(out, map[string]any{"uri": uri(dir, p), "type": 2})
	}
	for _, p := range removed {
		out = append(out, map[string]any{"uri": uri(dir, p), "type": 3})
	}
	return out
}

// packageName reads the package clause of a Go file.
func packageName(file string) (string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.PackageClauseOnly)
	if err != nil {
		return "", err
	}
	return f.Name.Name, nil
}
