package ports

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// The "Contrato: #n" / "Contract: #n" line of an issue description
// (interfaces.md). This is the only parser of that line: the adapters read the
// dependencies with it and the core reports the malformed lines with it.
var (
	contractLine = regexp.MustCompile(`(?im)^[ \t]*contra(?:to|ct)[ \t]*:(.*)(?:\r?\n|$)`)
	dependsLine  = regexp.MustCompile(`(?im)^[ \t]*depende de[ \t]*:(.*)$`)
	issueRefRE   = regexp.MustCompile(`#(\d+)`)
)

// ContractLine is one contract line of a description.
type ContractLine struct {
	Line int    // 1-based line of the description
	Text string // the line as written, trimmed
	Refs []string
}

// ParseContractLines returns the contract lines of body in order. A line
// without any "#<number>" has no Refs: it is malformed.
func ParseContractLines(body string) []ContractLine {
	var out []ContractLine
	for i, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		m := contractLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		out = append(out, ContractLine{Line: i + 1, Text: strings.TrimSpace(line), Refs: IssueRefs(m[1])})
	}
	return out
}

// IssueRefs returns the "#<number>" references in s, as numbers.
func IssueRefs(s string) []string {
	var out []string
	for _, m := range issueRefRE.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// HasContractLine reports whether body has a contract line.
func HasContractLine(body string) bool { return contractLine.MatchString(body) }

// RemoveContractLines returns body without its contract lines.
func RemoveContractLines(body string) string { return contractLine.ReplaceAllString(body, "") }

// DependsRefs returns the "#<number>" references on the "Depende de:" lines of
// body: the blocking dependencies written in the description. Both adapters
// read them with it, so they give the same result.
func DependsRefs(body string) []string {
	var out []string
	for _, m := range dependsLine.FindAllStringSubmatch(body, -1) {
		out = append(out, IssueRefs(m[1])...)
	}
	return out
}

// DependenciesOf returns what blocks the issue, in the order the adapters
// report it: the tracker's native blockers, then the "Depende de:" lines, then
// the contract lines of body. A ref appears once per kind and an issue never
// depends on itself. Every Dependency has ToRef == issueRef.
func DependenciesOf(issueRef string, nativeBlockers []string, body string) []Dependency {
	var deps []Dependency
	seen := map[string]bool{}
	add := func(from string, kind contracts.EdgeKind, source string) {
		if from == issueRef || seen[string(kind)+from] {
			return
		}
		seen[string(kind)+from] = true
		deps = append(deps, Dependency{FromRef: from, ToRef: issueRef, Kind: kind, Source: source})
	}
	for _, from := range nativeBlockers {
		add(from, contracts.EdgeBlocks, SourceNative)
	}
	for _, from := range DependsRefs(body) {
		add(from, contracts.EdgeBlocks, SourceDescription)
	}
	for _, l := range ParseContractLines(body) {
		for _, from := range l.Refs {
			add(from, contracts.EdgeContract, SourceDescription)
		}
	}
	return deps
}

// RefNumber parses a ref that is a number (an issue, milestone or PR number),
// failing with ErrInvalid otherwise.
func RefNumber(kind, ref string) (int, error) {
	n, err := strconv.Atoi(ref)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s ref %q is not a number: %w", kind, ref, ErrInvalid)
	}
	return n, nil
}
