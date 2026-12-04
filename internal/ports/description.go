package ports

import (
	"regexp"
	"strings"
)

// The "Contrato: #n" / "Contract: #n" line of an issue description
// (interfaces.md). This is the only parser of that line: the adapters read the
// dependencies with it and the core reports the malformed lines with it.
var (
	contractLine = regexp.MustCompile(`(?im)^[ \t]*contra(?:to|ct)[ \t]*:(.*)(?:\r?\n|$)`)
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
