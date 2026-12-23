package core

import (
	"math"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

func TestCheckRouteResult(t *testing.T) {
	tests := []struct {
		name, raw, problem string
	}{
		{"valid", `{"implementer":{"harness":"claude-code","model":"haiku"},"reviewer":{"harness":"opencode","model":"p/m"},"confidence":0.8,"reason":"small"}`, ""},
		{"unknown harness", `{"implementer":{"harness":"other","model":"haiku"},"reviewer":{"harness":"claude-code","model":"sonnet"},"confidence":0.8,"reason":"r"}`, "$.implementer.harness"},
		{"blank model", `{"implementer":{"harness":"claude-code","model":"haiku"},"reviewer":{"harness":"claude-code","model":"  "},"confidence":0.8,"reason":"r"}`, "$.reviewer.model"},
		{"confidence out of range", `{"implementer":{"harness":"claude-code","model":"haiku"},"reviewer":{"harness":"claude-code","model":"haiku"},"confidence":1.5,"reason":"r"}`, "$.confidence"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems, err := CheckRouteResult([]byte(tt.raw))
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.problem == "" && len(problems) > 0:
				t.Errorf("problems = %v", problems)
			case tt.problem != "" && !strings.Contains(strings.Join(problems, ";"), tt.problem):
				t.Errorf("problems = %v, want one at %s", problems, tt.problem)
			}
		})
	}
	if _, err := CheckRouteResult([]byte(`[]`)); err == nil {
		t.Error("a result that is not an object was accepted")
	}
}

func TestRouteSavings(t *testing.T) {
	cc := func(m string) contracts.RouteChoice { return contracts.RouteChoice{Harness: "claude-code", Model: m} }
	tests := []struct {
		name               string
		planned, suggested contracts.RouteChoice
		want               float64
		ok                 bool
	}{
		{"cheaper model", cc("sonnet"), cc("haiku"), 4, true},
		{"same model", cc("sonnet"), cc("claude-sonnet-5-5"), 0, true},
		{"dearer model costs more", cc("sonnet"), cc("opus"), -4, true},
		{"another harness", cc("sonnet"), contracts.RouteChoice{Harness: "opencode", Model: "p/m"}, 0, false},
		{"unknown family", cc("sonnet"), cc("claude-x-1"), 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := RouteSavings(tt.planned, tt.suggested, 6)
			if ok != tt.ok || math.Abs(got-tt.want) > 1e-9 {
				t.Errorf("RouteSavings = %v, %v; want %v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestEstimateSize(t *testing.T) {
	for _, tt := range []struct {
		criteria, areas int
		want            string
	}{{1, 1, SizeSmall}, {2, 0, SizeSmall}, {3, 1, SizeMedium}, {2, 2, SizeMedium}, {6, 1, SizeLarge}, {2, 3, SizeLarge}} {
		if got := EstimateSize(tt.criteria, tt.areas); got != tt.want {
			t.Errorf("EstimateSize(%d, %d) = %s, want %s", tt.criteria, tt.areas, got, tt.want)
		}
	}
}
