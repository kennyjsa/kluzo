package ports

import (
	"context"
	"errors"
)

// ErrIndexBuilding means the index has not been built yet, or is being
// rebuilt: the kluzo_code_* tools answer `unavailable` and the agent goes on
// with the tools of the harness.
var ErrIndexBuilding = errors.New("code index is not ready")

// Directions of a Refs query.
const (
	RefsCallers = "callers"
	RefsCallees = "callees"
)

// CodeMapper is a deterministic index of the code of one workspace (ADR 0021).
// It wraps an external tool; the agent reaches it only through the
// kluzo_code_* tools of the MCP of Kluzo. Every query answers from the index
// built by the last Update, and fails with ErrIndexBuilding before the first.
type CodeMapper interface {
	// Map returns a summary of the files and main symbols under the paths
	// (globs; none means the whole repository), most central first, in about
	// MaxTokens tokens (four characters each; 0 means no limit).
	Map(ctx context.Context, q MapQuery) (string, error)
	// Find returns the symbols whose qualified name contains Query, filtered
	// by Kind when it is set, in a stable order.
	Find(ctx context.Context, q FindQuery) ([]Symbol, error)
	// Refs returns the callers or the callees of a symbol, in a stable order.
	// A Direction other than RefsCallers or RefsCallees fails with ErrInvalid.
	Refs(ctx context.Context, q RefsQuery) ([]Ref, error)
	// Update builds the index at the commit tip, or brings an existing one to
	// it. Calling it again with the same tip changes nothing. An unknown tip
	// fails with ErrNotFound.
	Update(ctx context.Context, tip string) error
}

// MapQuery is the input of CodeMapper.Map.
type MapQuery struct {
	Paths     []string
	MaxTokens int
}

// FindQuery is the input of CodeMapper.Find.
type FindQuery struct {
	Query string
	Kind  string // "func", "type"…; empty for any
}

// RefsQuery is the input of CodeMapper.Refs.
type RefsQuery struct {
	Symbol    string // qualified, as Symbol.Symbol: "agenda.NewSlot"
	Direction string // RefsCallers or RefsCallees
}

// Symbol is a definition in the index.
type Symbol struct {
	Symbol    string `json:"symbol"`
	Kind      string `json:"kind"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Signature string `json:"signature"`
}

// Ref is a place that refers to a symbol, or that a symbol refers to.
type Ref struct {
	Symbol string `json:"symbol"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
}
