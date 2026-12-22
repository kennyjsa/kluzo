// Package contracts holds the types and closed vocabularies shared by every
// layer (docs/architecture/packages.md). It contains no logic. config, prompt,
// mcp and the harness adapters all read the same lists from here.
package contracts

import (
	"embed"
	"strings"
)

// ProtocolVersion is the version of the Kluzo agent protocol implemented by
// this binary (docs/contracts/prompt.md). A role declares the version it was
// written for in its frontmatter (`protocol:`), and the two must match.
const ProtocolVersion = 1

// Tools returns the canonical tool vocabulary of a role's `tools:` list
// (docs/contracts/config.md). Each harness adapter translates these names.
func Tools() []string { return []string{"read", "edit", "bash", "test"} }

// WriteTools returns the canonical tools that let a role change the worktree
// or run code. A read-only role (the reviewer, ADR 0020) cannot have them.
func WriteTools() []string { return []string{"edit", "bash"} }

// MCPTools returns the kluzo_* tools a role can list in `mcp:`
// (docs/contracts/mcp.md).
func MCPTools() []string {
	return []string{
		"kluzo_context", "kluzo_changes", "kluzo_decisions",
		"kluzo_code_map", "kluzo_code_find", "kluzo_code_refs",
		"kluzo_decision", "kluzo_ask", "kluzo_propose_node", "kluzo_result",
	}
}

// ReservedMarkers returns the untrusted-data delimiters that a role body must
// not contain (docs/contracts/prompt.md).
func ReservedMarkers() []string { return []string{"<<<UNTRUSTED", "UNTRUSTED:"} }

//go:embed schemas/*.json
var schemaFS embed.FS

// OutputSchemas returns the names of the role output schemas built into the
// binary (docs/contracts/results.md), sorted. A project can add more, or
// override these, in .kluzo/schemas/.
func OutputSchemas() []string {
	entries, err := schemaFS.ReadDir("schemas")
	if err != nil {
		panic(err) // the embedded directory always exists
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = strings.TrimSuffix(e.Name(), ".json")
	}
	return names
}

// OutputSchema returns the JSON Schema text of a built-in output schema.
func OutputSchema(name string) ([]byte, bool) {
	data, err := schemaFS.ReadFile("schemas/" + name + ".json")
	return data, err == nil
}

// CacheEcosystems returns the ecosystems `caches:` accepts (ADR 0025).
func CacheEcosystems() []string { return []string{"go", "node", "python", "rust", "java"} }

// MaxResultCorrections is how many invalid kluzo_result calls a session may
// have corrected: the session ends on the call after the last one allowed
// (docs/contracts/mcp.md).
const MaxResultCorrections = 3

// ResultFormat is the format of the fields of a result that agents most often
// get wrong. The error of a refused kluzo_result and the delivery section of
// the prompt carry the same text.
const ResultFormat = "evidence items are `path:line` or `path:Name`, never a bare path " +
	"(for example `internal/config/config_test.go:TestFallbackModel`); " +
	"`test` is `pkg.TestName` with the package path, or `none` with a `reason`; " +
	"each item of `gaps` has exactly `title`, `why` and `blocking` (no `rationale`), " +
	"and each item of `decisions` has exactly `title` and `rationale`."

// NodeResultExample is a minimal valid node-result, with a gap and evidence in
// the accepted format.
const NodeResultExample = `{"v":1,"status":"done","summary":"Fallback model is read from the config.",` +
	`"criteria":[{"id":"AC1","evidence":["internal/config/config.go:41","internal/config/config_test.go:TestFallbackModel"],"test":"internal/config.TestFallbackModel"}],` +
	`"files_changed":["internal/config/config.go","internal/config/config_test.go"],` +
	`"tests":{"added":1,"command":"go test ./internal/config/..."},` +
	`"decisions":[{"title":"Default stays empty","rationale":"No caller needs one."}],` +
	`"gaps":[{"title":"Document the key","why":"docs/config.md does not mention it.","blocking":false}]}`
