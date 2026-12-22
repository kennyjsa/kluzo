package contracts

// RouterRole is the name of the role that suggests a model per node
// (docs/contracts/results.md#route-result-router).
const RouterRole = "router"

// RouteChoice is the harness and model suggested, or planned, for one role.
type RouteChoice struct {
	Harness string `json:"harness"`
	Model   string `json:"model"`
}

// RoutePair is a choice for each role the router looks at.
type RoutePair struct {
	Implementer RouteChoice `json:"implementer"`
	Reviewer    RouteChoice `json:"reviewer"`
}

// RouteSuggestion is what the router delivers (the route-result, without its
// summary, decisions and gaps).
type RouteSuggestion struct {
	RoutePair
	Confidence float64 `json:"confidence"`
	Reason     string  `json:"reason"`
}

// NodeRouted is the payload of node.routed: the suggestion of the router for a
// node and what the plan runs it with. Suggestion is nil, and Error says why,
// when the router did not deliver; the node ran anyway.
type NodeRouted struct {
	Planned    RoutePair        `json:"planned"`
	Suggestion *RouteSuggestion `json:"suggestion,omitempty"`
	Error      string           `json:"error,omitempty"`
}
