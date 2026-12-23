package contracttest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/ports"
)

// CodeMapperEnv is a code mapper over a repository, with what the suite checks.
type CodeMapperEnv struct {
	// Mapper is fresh: Update was never called.
	Mapper ports.CodeMapper
	// Tip is a commit of the repository.
	Tip string
	// Known is a symbol defined at Tip, found by its qualified name, with a
	// Kind no other symbol that contains that name has.
	Known ports.Symbol
	// Caller is a ref (symbol, path and line) that calls Known.
	Caller ports.Ref
}

// RunCodeMapper runs the ports.CodeMapper contract.
func RunCodeMapper(t *testing.T, e CodeMapperEnv) {
	t.Helper()
	ctx := context.Background()
	m := e.Mapper

	t.Run("not ready before the first update", func(t *testing.T) {
		if _, err := m.Find(ctx, ports.FindQuery{Query: e.Known.Symbol}); !errors.Is(err, ports.ErrIndexBuilding) {
			t.Errorf("Find before Update: %v, want ErrIndexBuilding", err)
		}
		if _, err := m.Refs(ctx, ports.RefsQuery{Symbol: e.Known.Symbol, Direction: ports.RefsCallers}); !errors.Is(err, ports.ErrIndexBuilding) {
			t.Errorf("Refs before Update: %v, want ErrIndexBuilding", err)
		}
		if _, err := m.Map(ctx, ports.MapQuery{}); !errors.Is(err, ports.ErrIndexBuilding) {
			t.Errorf("Map before Update: %v, want ErrIndexBuilding", err)
		}
	})
	t.Run("unknown tip", func(t *testing.T) {
		if err := m.Update(ctx, "0000000000000000000000000000000000000000"); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("Update(unknown) = %v, want ErrNotFound", err)
		}
	})
	for range 2 { // the second call changes nothing
		if err := m.Update(ctx, e.Tip); err != nil {
			t.Fatalf("Update(%s): %v", e.Tip, err)
		}
	}
	t.Run("find", func(t *testing.T) {
		got, err := m.Find(ctx, ports.FindQuery{Query: e.Known.Symbol})
		if err != nil || !slices.Contains(got, e.Known) {
			t.Errorf("Find(%q) = %v, %v; want it to hold %v", e.Known.Symbol, got, err, e.Known)
		}
		if got, err = m.Find(ctx, ports.FindQuery{Query: e.Known.Symbol, Kind: e.Known.Kind}); err != nil || !slices.Contains(got, e.Known) {
			t.Errorf("Find with its kind = %v, %v; want it to hold %v", got, err, e.Known)
		}
		if got, err = m.Find(ctx, ports.FindQuery{Query: e.Known.Symbol, Kind: "no-such-kind"}); err != nil || len(got) != 0 {
			t.Errorf("Find with another kind = %v, %v; want none", got, err)
		}
		if got, err = m.Find(ctx, ports.FindQuery{Query: "NoSuchSymbolAnywhere"}); err != nil || len(got) != 0 {
			t.Errorf("Find(unknown) = %v, %v; want none and no error", got, err)
		}
	})
	t.Run("refs", func(t *testing.T) {
		got, err := m.Refs(ctx, ports.RefsQuery{Symbol: e.Known.Symbol, Direction: ports.RefsCallers})
		if err != nil || !slices.Contains(got, e.Caller) {
			t.Errorf("callers of %s = %v, %v; want %v", e.Known.Symbol, got, err, e.Caller)
		}
		got, err = m.Refs(ctx, ports.RefsQuery{Symbol: e.Caller.Symbol, Direction: ports.RefsCallees})
		if err != nil || !slices.ContainsFunc(got, func(r ports.Ref) bool { return r.Symbol == e.Known.Symbol }) {
			t.Errorf("callees of %s = %v, %v; want %s", e.Caller.Symbol, got, err, e.Known.Symbol)
		}
		if _, err = m.Refs(ctx, ports.RefsQuery{Symbol: e.Known.Symbol, Direction: "sideways"}); !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("Refs(sideways) = %v, want ErrInvalid", err)
		}
	})
	t.Run("map", func(t *testing.T) {
		got, err := m.Map(ctx, ports.MapQuery{Paths: []string{e.Known.Path}})
		if err != nil || !strings.Contains(got, e.Known.Path) {
			t.Errorf("Map(%s) = %q, %v; want it to name the file", e.Known.Path, got, err)
		}
		const tokens = 5
		if got, err = m.Map(ctx, ports.MapQuery{MaxTokens: tokens}); err != nil || len(got) > tokens*4 {
			t.Errorf("Map(MaxTokens %d) is %d bytes, %v; want at most %d", tokens, len(got), err, tokens*4)
		}
	})
}
