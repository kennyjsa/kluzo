package lsp

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/kennyjsa/kluzo/internal/ports"
)

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

type docSymbol struct {
	Name           string   `json:"name"`
	Kind           int      `json:"kind"`
	Range          lspRange `json:"range"`
	SelectionRange lspRange `json:"selectionRange"`
}

// callItem is an item of the call hierarchy; it goes back to gopls as it came.
type callItem struct {
	Name           string         `json:"name"`
	Kind           int            `json:"kind"`
	Detail         string         `json:"detail,omitempty"`
	URI            string         `json:"uri"`
	Range          lspRange       `json:"range"`
	SelectionRange lspRange       `json:"selectionRange"`
	Data           map[string]any `json:"data,omitempty"`
}

type call struct {
	From       callItem   `json:"from"`
	To         callItem   `json:"to"`
	FromRanges []lspRange `json:"fromRanges"`
}

// kinds maps the symbol kinds of the protocol that the index keeps.
var kinds = map[int]string{
	6: "method", 12: "func", 5: "type", 11: "type", 23: "type", 13: "var", 14: "const",
}

// symbols asks gopls for the top-level definitions of a file.
func (m *Mapper) symbols(ctx context.Context, rel string) ([]entry, error) {
	var docs []docSymbol
	err := m.cli.call(ctx, "textDocument/documentSymbol", map[string]any{
		"textDocument": map[string]any{"uri": uri(m.cfg.Dir, rel)},
	}, &docs)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(m.cfg.Dir, filepath.FromSlash(rel))
	pkg, err := packageName(file)
	if err != nil {
		return nil, nil // a file that does not parse has no symbols
	}
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(src), "\n")
	var out []entry
	for _, d := range docs {
		kind, ok := kinds[d.Kind]
		if !ok {
			continue
		}
		line := d.SelectionRange.Start.Line
		out = append(out, entry{
			Symbol: ports.Symbol{Symbol: pkg + "." + qualify(d.Name), Kind: kind, Path: rel, Line: line + 1,
				Signature: signature(lines[line])},
			col: d.SelectionRange.Start.Character,
		})
	}
	return out, nil
}

// qualify turns the name of a method, "(*T).M" or "(T).M", into "T.M".
func qualify(name string) string {
	if rest, ok := strings.CutPrefix(name, "("); ok {
		recv, method, _ := strings.Cut(rest, ")")
		return strings.TrimPrefix(recv, "*") + method
	}
	return name
}

// signature is the declaration line without its opening brace.
func signature(line string) string {
	return strings.TrimSuffix(strings.TrimSpace(line), " {")
}
