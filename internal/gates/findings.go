package gates

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// severityRank orders the SARIF levels; "none" is below every threshold.
var severityRank = map[string]int{"none": 0, contracts.SeverityNote: 1, contracts.SeverityWarning: 2, contracts.SeverityError: 3}

// lineFinding is a line `file:line: message`, with an optional column.
var lineFinding = regexp.MustCompile(`^([^\s:][^:]*):(\d+):(?:\d+:)?\s*(.+)$`)

// parseLine reads one line of a checker as a finding; lines have no
// severity, so each one counts as an error.
func parseLine(l string) (ports.TestFailure, bool) {
	m := lineFinding.FindStringSubmatch(strings.TrimRight(l, "\r\n"))
	if m == nil {
		return ports.TestFailure{}, false
	}
	n, _ := strconv.Atoi(m[2])
	return ports.TestFailure{Test: "finding", File: m[1], Line: n, Message: strings.TrimSpace(m[3])}, true
}

// lineFindings reads the findings of a text, one per line.
func lineFindings(text string) []ports.TestFailure {
	var out []ports.TestFailure
	for _, l := range strings.Split(text, "\n") {
		if f, ok := parseLine(l); ok && len(out) < 4*failuresMax {
			out = append(out, f)
		}
	}
	return out
}

type sarifLog struct {
	Runs []struct {
		Tool struct {
			Driver struct {
				Name  string `json:"name"`
				Rules []struct {
					ID                   string `json:"id"`
					DefaultConfiguration struct {
						Level string `json:"level"`
					} `json:"defaultConfiguration"`
				} `json:"rules"`
			} `json:"driver"`
		} `json:"tool"`
		Results []struct {
			RuleID  string `json:"ruleId"`
			Level   string `json:"level"`
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
			Locations []struct {
				PhysicalLocation struct {
					ArtifactLocation struct {
						URI string `json:"uri"`
					} `json:"artifactLocation"`
					Region struct {
						StartLine int `json:"startLine"`
					} `json:"region"`
				} `json:"physicalLocation"`
			} `json:"locations"`
		} `json:"results"`
	} `json:"runs"`
}

// sarifFindings reads a SARIF 2.1.0 log and gives the results whose level is
// at or above failOn. A result without a level takes the one of its rule, then
// "warning", as the SARIF spec says.
func sarifFindings(data []byte, failOn string) ([]ports.TestFailure, error) {
	var log sarifLog
	if err := json.Unmarshal(data, &log); err != nil {
		return nil, fmt.Errorf("not SARIF: %w", err)
	}
	var out []ports.TestFailure
	for _, run := range log.Runs {
		ruleLevel := map[string]string{}
		for _, r := range run.Tool.Driver.Rules {
			ruleLevel[r.ID] = r.DefaultConfiguration.Level
		}
		for _, res := range run.Results {
			level := res.Level
			if level == "" {
				level = ruleLevel[res.RuleID]
			}
			if level == "" {
				level = contracts.SeverityWarning
			}
			if severityRank[level] < severityRank[failOn] || severityRank[level] == 0 {
				continue
			}
			f := ports.TestFailure{Test: res.RuleID, Message: fmt.Sprintf("%s: %s", level, res.Message.Text)}
			if f.Test == "" {
				f.Test = run.Tool.Driver.Name
			}
			if len(res.Locations) > 0 {
				loc := res.Locations[0].PhysicalLocation
				f.File, f.Line = strings.TrimPrefix(loc.ArtifactLocation.URI, "file://"), loc.Region.StartLine
			}
			out = append(out, f)
		}
	}
	return out, nil
}
