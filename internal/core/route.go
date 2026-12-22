package core

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// CheckRouteResult reports why a route-result is not a suggestion this
// version can compare with the plan: a model that is blank, or a harness it
// does not know (a project schema may be looser than the built-in one).
func CheckRouteResult(raw json.RawMessage) ([]string, error) {
	var res contracts.RouteSuggestion
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("route-result: %w", err)
	}
	var problems []string
	for _, c := range []struct {
		path   string
		choice contracts.RouteChoice
	}{{"$.implementer", res.Implementer}, {"$.reviewer", res.Reviewer}} {
		if c.choice.Harness != "claude-code" && c.choice.Harness != "opencode" {
			problems = append(problems, fmt.Sprintf("%s.harness: %q is not claude-code or opencode", c.path, c.choice.Harness))
		}
		if strings.TrimSpace(c.choice.Model) == "" {
			problems = append(problems, c.path+".model: required")
		}
	}
	if res.Confidence < 0 || res.Confidence > 1 {
		problems = append(problems, "$.confidence: must be between 0 and 1")
	}
	return problems, nil
}

// modelWeights is the relative price of a Claude model family (list price per
// token: haiku 1, sonnet 3, opus 5).
var modelWeights = []struct {
	family string
	weight float64
}{{"haiku", 1}, {"sonnet", 3}, {"opus", 5}}

func modelWeight(c contracts.RouteChoice) (float64, bool) {
	if c.Harness != "claude-code" {
		return 0, false
	}
	for _, w := range modelWeights {
		if strings.Contains(c.Model, w.family) {
			return w.weight, true
		}
	}
	return 0, false
}

// RouteSavings estimates what following the suggestion would have saved on the
// implementer's work of a node that cost costUSD on the planned model: the
// cost scales with the relative price of the two models. Negative when the
// suggestion was dearer. ok is false when the models cannot be compared (a
// harness or a model that is not a known Claude family).
func RouteSavings(planned, suggested contracts.RouteChoice, costUSD float64) (savings float64, ok bool) {
	from, okFrom := modelWeight(planned)
	to, okTo := modelWeight(suggested)
	if !okFrom || !okTo {
		return 0, false
	}
	return costUSD * (1 - to/from), true
}

// Sizes of a node the router reads.
const (
	SizeSmall  = "small"
	SizeMedium = "medium"
	SizeLarge  = "large"
)

// EstimateSize is the size of a node from what its issue declares: the number
// of acceptance criteria and of areas. The plan has no estimate of its own.
func EstimateSize(criteria, areas int) string {
	switch {
	case criteria >= 6 || areas >= 3:
		return SizeLarge
	case criteria <= 2 && areas <= 1:
		return SizeSmall
	}
	return SizeMedium
}
