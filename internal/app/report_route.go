package app

import (
	"encoding/json"
	"fmt"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/store"
)

// ReportRoute compares the suggestion of the router for a node with what
// happened to it (routing.mode: suggest).
type ReportRoute struct {
	Planned contracts.RoutePair `json:"planned"`
	// Suggestion is absent, and Error says why, when the router did not deliver.
	Suggestion *contracts.RouteSuggestion `json:"suggestion,omitempty"`
	Error      string                     `json:"error,omitempty"`
	// SameAsPlan says the suggestion is the plan's own choice for both roles.
	SameAsPlan bool `json:"same_as_plan"`
	// FirstPass says the node integrated with no return; Rounds and Attempts
	// are the review rounds and attempts it took.
	FirstPass bool `json:"first_pass"`
	Rounds    int  `json:"rounds"`
	Attempts  int  `json:"attempts"`
	// CostUSD is what the node spent without the router; RouterCostUSD, what
	// the router spent on it.
	CostUSD       float64 `json:"cost_usd"`
	RouterCostUSD float64 `json:"router_cost_usd"`
	// SavingsUSD estimates what following the suggestion would have saved on
	// the implementer's model (core.RouteSavings); null when the models cannot
	// be compared or the router gave none.
	SavingsUSD *float64 `json:"estimated_savings_usd"`
}

// ReportRouting totals the router of the milestone; absent when no node was routed.
type ReportRouting struct {
	Nodes         int     `json:"nodes"`
	Suggestions   int     `json:"suggestions"`
	Failures      int     `json:"failures"`
	RouterCostUSD float64 `json:"router_cost_usd"`
	// SavingsUSD is the sum of the estimates, and Net the savings minus the
	// cost of the router.
	SavingsUSD    float64 `json:"estimated_savings_usd"`
	NetSavingsUSD float64 `json:"net_savings_usd"`
}

// addRouting fills the route of the nodes the router looked at and the totals,
// from the node.routed events and the sessions of the router. It runs after
// addCost: the cost of a node there includes the router.
func addRouting(out *ReportOutput, snap store.Snapshot, events []store.Event) error {
	id := map[string]string{}
	for _, n := range snap.Nodes {
		id[n.IssueRef] = n.ID
	}
	routed := map[string]contracts.NodeRouted{}
	for _, e := range events {
		if e.Kind != contracts.EventNodeRouted {
			continue
		}
		var p contracts.NodeRouted
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return fmt.Errorf("event %s: %w", e.ID, err)
		}
		routed[e.NodeID] = p
	}
	spent := map[string]int64{}
	for _, s := range snap.Sessions {
		if s.Role == contracts.RouterRole {
			spent[s.NodeID] += s.CostUSDMicros
		}
	}
	var total ReportRouting
	for i := range out.Nodes {
		n := &out.Nodes[i]
		p, ok := routed[id[n.Issue]]
		if !ok {
			continue
		}
		router := config.USD(spent[id[n.Issue]])
		r := &ReportRoute{Planned: p.Planned, Suggestion: p.Suggestion, Error: p.Error,
			FirstPass: n.State == string(core.NodeIntegrated) && len(n.Returns) == 0, Rounds: n.Rounds, Attempts: n.Attempts,
			CostUSD: n.Cost.CostUSD - router, RouterCostUSD: router}
		total.Nodes++
		total.RouterCostUSD += router
		if p.Suggestion == nil {
			total.Failures++
		} else {
			total.Suggestions++
			r.SameAsPlan = p.Suggestion.RoutePair == p.Planned
			if saved, ok := core.RouteSavings(p.Planned.Implementer, p.Suggestion.Implementer, r.CostUSD); ok {
				r.SavingsUSD = &saved
				total.SavingsUSD += saved
			}
		}
		n.Route = r
	}
	if total.Nodes > 0 {
		total.NetSavingsUSD = total.SavingsUSD - total.RouterCostUSD
		out.Routing = &total
	}
	return nil
}
