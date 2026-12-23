package opencode

import (
	"fmt"
	"slices"

	"github.com/kennyjsa/kluzo/internal/ports"
)

// builtinTools maps the canonical tools of a role to the tools of OpenCode.
// test and bash both need bash; test alone only runs the Verify commands.
var builtinTools = map[string][]string{
	"read": {"read", "glob", "grep"},
	"edit": {"edit", "write"},
	"bash": {"bash"},
	"test": {"bash"},
}

// toolSet is what a session may use: the tools made available, the commands
// bash is limited to, and the MCP tools of Kluzo.
type toolSet struct {
	available []string
	bashAllow []string
	mcp       []string
}

func mapTools(canonical, verify, mcpTools []string) (toolSet, error) {
	var ts toolSet
	for _, c := range canonical {
		native, ok := builtinTools[c]
		if !ok {
			return toolSet{}, fmt.Errorf("tool %q has no OpenCode mapping", c)
		}
		for _, n := range native {
			if !slices.Contains(ts.available, n) {
				ts.available = append(ts.available, n)
			}
		}
	}
	if slices.Contains(canonical, "test") && !slices.Contains(canonical, "bash") {
		ts.bashAllow = slices.Clone(verify)
	}
	ts.mcp = slices.Clone(mcpTools)
	return ts, nil
}

// expectedInit is the exact list of tools the init message must show.
func (ts toolSet) expectedInit() []string {
	all := append(slices.Clone(ts.available), ts.mcp...)
	slices.Sort(all)
	return slices.Compact(all)
}

func (rt *Runtime) createRequest(spec ports.SessionSpec, ts toolSet) createRequest {
	auth := map[string]string{"Authorization": "Bearer " + spec.MCPToken}
	req := createRequest{
		Directory: spec.Workdir, Model: spec.Role.Model, System: spec.System,
		Tools: ts.expectedInit(), BashAllow: ts.bashAllow,
		MCP:      endpoint{URL: spec.MCPEndpoint, Headers: auth},
		Hook:     hook{endpoint: endpoint{URL: spec.HookEndpoint, Headers: auth}, TimeoutSeconds: 10, OnFailure: "block"},
		Env:      rt.env(spec),
		MaxTurns: spec.Role.MaxTurns,
	}
	if b := spec.MaxBudgetUSDMicros; b > 0 {
		req.MaxBudgetUSD = float64(b) / 1e6
	}
	return req
}
