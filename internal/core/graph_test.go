package core

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// agenda builds the example milestone used across the docs and the prototype:
// #41 → #42 → #45 → #47 is the critical path; #43 publishes a contract for #44.
func agenda() Graph {
	n := func(id string, s NodeState, areas ...string) GraphNode {
		return GraphNode{ID: id, State: s, Areas: areas}
	}
	return Graph{
		Nodes: map[string]GraphNode{
			"41": n("41", NodePlanned, "agenda"),
			"42": n("42", NodePlanned, "agenda"),
			"43": n("43", NodePlanned, "api-contract"),
			"44": n("44", NodePlanned, "web-agenda"),
			"45": n("45", NodePlanned, "notify"),
			"46": n("46", NodePlanned, "agenda-acl"),
			"47": n("47", NodePlanned, "e2e"),
		},
		Edges: []Edge{
			{"41", "42", contracts.EdgeBlocks, ""},
			{"43", "44", contracts.EdgeContract, ""},
			{"44", "46", contracts.EdgeContract, ""},
			{"42", "45", contracts.EdgeBlocks, ""},
			{"45", "47", contracts.EdgeBlocks, ""},
			{"46", "47", contracts.EdgeBlocks, ""},
		},
	}
}

func set(g Graph, id string, s NodeState) {
	n := g.Nodes[id]
	n.State = s
	g.Nodes[id] = n
}

func TestValidate(t *testing.T) {
	if err := agenda().Validate(); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}

	cyclic := agenda()
	cyclic.Edges = append(cyclic.Edges, Edge{"47", "41", contracts.EdgeBlocks, ""})
	if err := cyclic.Validate(); !errors.Is(err, ErrCycle) {
		t.Fatalf("cycle not detected: %v", err)
	}

	broken := agenda()
	broken.Edges = append(broken.Edges,
		Edge{"99", "41", contracts.EdgeBlocks, ""},
		Edge{"42", "42", contracts.EdgeBlocks, ""},
		Edge{"41", "43", contracts.EdgeConflict, ""},
	)
	n := broken.Nodes["43"]
	n.Areas = nil
	broken.Nodes["43"] = n
	err := broken.Validate()
	for _, want := range []error{ErrUnknownNode, ErrSelfEdge, ErrEdgeKind, ErrNoArea} {
		if !errors.Is(err, want) {
			t.Errorf("Validate() = %v, want it to include %v", err, want)
		}
	}
}

func TestReady(t *testing.T) {
	g := agenda()
	if got, want := g.Ready(), []string{"41", "43"}; !slices.Equal(got, want) {
		t.Fatalf("Ready() = %v, want %v", got, want)
	}

	// #42 waits until #41 is integrated, not merely reviewed.
	set(g, "41", NodeGating)
	if slices.Contains(g.Ready(), "42") {
		t.Fatal("#42 ready before #41 is integrated")
	}
	set(g, "41", NodeIntegrated)
	if !slices.Contains(g.Ready(), "42") {
		t.Fatal("#42 not ready after #41 integrated")
	}

	// #44 only needs #43's contract published.
	n := g.Nodes["43"]
	n.State, n.ContractPublished = NodeRunning, true
	g.Nodes["43"] = n
	if !slices.Contains(g.Ready(), "44") {
		t.Fatal("#44 not ready after #43 published its contract")
	}
}

// On the approval, a node whose dependencies are met gets orch/ready, the
// others orch/planned (state-machine.md, labels).
func TestApprovalLabels(t *testing.T) {
	var got []string
	for _, l := range agenda().ApprovalLabels() {
		got = append(got, l.Node+"="+l.Label)
	}
	want := []string{"41=orch/ready", "42=orch/planned", "43=orch/ready", "44=orch/planned", "45=orch/planned", "46=orch/planned", "47=orch/planned"}
	if !slices.Equal(got, want) {
		t.Errorf("ApprovalLabels() = %v, want %v", got, want)
	}
}

func TestCriticalWeights(t *testing.T) {
	g := agenda()
	w := g.CriticalWeights()
	// 41 → 42 → 45 → 47 = 4 units; 43 → 44 → 46 → 47 = 4 units.
	if w["41"] != 4 || w["43"] != 4 || w["47"] != 1 {
		t.Fatalf("weights = %v", w)
	}
	n := g.Nodes["42"]
	n.EstimateHours = 5
	g.Nodes["42"] = n
	set(g, "41", NodeIntegrated)
	if w := g.CriticalWeights(); w["41"] != 7 || w["42"] != 7 {
		t.Fatalf("weights after estimate = %v, want 41 = 7 (integrated counts 0), 42 = 7", w)
	}
}

func TestNextToDispatch(t *testing.T) {
	g := agenda()

	// v0.1: one at a time. Ties on weight go to the smallest ID.
	if got := g.NextToDispatch(1); !slices.Equal(got, []string{"41"}) {
		t.Fatalf("NextToDispatch(1) = %v, want [41]", got)
	}
	// With room for three, both ready nodes start.
	if got := g.NextToDispatch(3); !slices.Equal(got, []string{"41", "43"}) {
		t.Fatalf("NextToDispatch(3) = %v, want [41 43]", got)
	}
	// An active node uses a slot.
	set(g, "41", NodeRunning)
	if got := g.NextToDispatch(1); got != nil {
		t.Fatalf("NextToDispatch(1) with one active = %v, want none", got)
	}
}

func TestDispatchRespectsAreas(t *testing.T) {
	g := Graph{Nodes: map[string]GraphNode{
		"1": {ID: "1", State: NodeRunning, Areas: []string{"agenda"}},
		"2": {ID: "2", State: NodePlanned, Areas: []string{"agenda"}},
		"3": {ID: "3", State: NodePlanned, Areas: []string{"auth", SharedArea}},
		"4": {ID: "4", State: NodePlanned, Areas: []string{"auth"}},
		"5": {ID: "5", State: NodePlanned, Areas: []string{SharedArea}},
	}}
	got := g.NextToDispatch(10)
	// 2 conflicts with the active 1; 4 conflicts with 3 (picked first by ID);
	// shared never conflicts.
	if want := []string{"3", "5"}; !slices.Equal(got, want) {
		t.Fatalf("NextToDispatch = %v, want %v", got, want)
	}
	if c := g.Conflicts(); len(c) != 2 {
		t.Fatalf("Conflicts() = %v, want 1–2 (agenda) and 3–4 (auth)", c)
	}
}

func TestBlockedNodeKeepsItsArea(t *testing.T) {
	g := Graph{Nodes: map[string]GraphNode{
		"1": {ID: "1", State: NodeBlocked, Areas: []string{"agenda"}},
		"2": {ID: "2", State: NodePlanned, Areas: []string{"agenda"}},
	}}
	if got := g.NextToDispatch(5); got != nil {
		t.Fatalf("dispatched %v into the area of a blocked node", got)
	}
}

// References are compared as numbers when both are numeric: 9 before 10.
func TestNextToDispatchTieBreaksNumerically(t *testing.T) {
	g := Graph{Nodes: map[string]GraphNode{}}
	for _, id := range []string{"10", "9", "100", "x"} {
		g.Nodes[id] = GraphNode{ID: id, State: NodePlanned, Areas: []string{SharedArea}}
	}
	g.Nodes["11"] = GraphNode{ID: "11", State: NodeReady, Areas: []string{SharedArea}} // already moved to ready
	if got, want := g.NextToDispatch(10), []string{"9", "10", "11", "100", "x"}; !slices.Equal(got, want) {
		t.Errorf("NextToDispatch() = %v, want %v", got, want)
	}
	if got, want := g.Ready(), []string{"9", "10", "100", "x"}; !slices.Equal(got, want) {
		t.Errorf("Ready() = %v, want %v", got, want)
	}
}

func TestNextToIntegrate(t *testing.T) {
	node := func(s NodeState, areas ...string) GraphNode { return GraphNode{State: s, Areas: areas} }
	for _, tt := range []struct {
		name  string
		nodes map[string]GraphNode
		want  string
	}{
		{"the smallest queued reference", map[string]GraphNode{"10": node(NodeQueued, "a"), "9": node(NodeQueued, "b")}, "9"},
		{"one integrates at a time", map[string]GraphNode{"1": node(NodeIntegrating, "a"), "2": node(NodeQueued, "b")}, ""},
		{"a queued node waits for a running node of its area", map[string]GraphNode{"1": node(NodeQueued, "a"), "2": node(NodeRunning, "a"), "3": node(NodeQueued, "b")}, "3"},
		{"the shared area does not hold the queue", map[string]GraphNode{"1": node(NodeQueued, SharedArea), "2": node(NodeRunning, SharedArea)}, "1"},
		{"nothing queued", map[string]GraphNode{"1": node(NodeIntegrated, "a")}, ""},
	} {
		got, ok := Graph{Nodes: tt.nodes}.NextToIntegrate()
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("%s: %q %v, want %q", tt.name, got, ok, tt.want)
		}
	}
}

func TestAreaDeviation(t *testing.T) {
	if got := AreaDeviation([]string{"agenda"}, []string{"auth", SharedArea, "agenda", "billing", "auth"}); !slices.Equal(got, []string{"auth", "billing"}) {
		t.Errorf("AreaDeviation = %v", got)
	}
	if got := AreaDeviation([]string{"agenda"}, []string{"agenda", SharedArea}); got != nil {
		t.Errorf("AreaDeviation within the declared areas = %v", got)
	}
}

// A blocked node takes its areas but holds no slot (ADR 0028, D5).
func TestBlockedHoldsAreasNotSlot(t *testing.T) {
	node := func(id string, s NodeState, areas ...string) GraphNode {
		return GraphNode{ID: id, State: s, Areas: areas}
	}
	tests := []struct {
		name     string
		nodes    []GraphNode
		max      int
		dispatch []string
		integ    string
	}{
		{"blocked frees the slot", []GraphNode{node("1", NodeBlocked, "a"), node("2", NodePlanned, "b")}, 1, []string{"2"}, ""},
		{"blocked keeps the area", []GraphNode{node("1", NodeBlocked, "a"), node("2", NodePlanned, "a")}, 1, nil, ""},
		{"running holds the slot", []GraphNode{node("1", NodeRunning, "a"), node("2", NodePlanned, "b")}, 1, nil, ""},
		{"blocked and running, N=2", []GraphNode{node("1", NodeBlocked, "a"), node("2", NodeRunning, "b"), node("3", NodePlanned, "c")}, 2, []string{"3"}, ""},
		{"blocked and running, N=1", []GraphNode{node("1", NodeBlocked, "a"), node("2", NodeRunning, "b"), node("3", NodePlanned, "c")}, 1, nil, ""},
		{"queued waits for blocked area", []GraphNode{node("1", NodeBlocked, "a"), node("2", NodeQueued, "a")}, 1, nil, ""},
		{"queued goes past blocked in other area", []GraphNode{node("1", NodeBlocked, "a"), node("2", NodeQueued, "b")}, 1, nil, "2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := Graph{Nodes: map[string]GraphNode{}}
			for _, n := range tt.nodes {
				g.Nodes[n.ID] = n
			}
			if got := g.NextToDispatch(tt.max); !slices.Equal(got, tt.dispatch) {
				t.Errorf("NextToDispatch(%d) = %v, want %v", tt.max, got, tt.dispatch)
			}
			if got, _ := g.NextToIntegrate(); got != tt.integ {
				t.Errorf("NextToIntegrate() = %q, want %q", got, tt.integ)
			}
		})
	}
}

// HoldsSlot is the one definition of the work slot, and HoldsMergeQueue is the
// merge queue rule apart from it (ADR 0028, D5).
func TestHoldsSlot(t *testing.T) {
	tests := []struct {
		state NodeState
		slot  bool
		queue bool
	}{
		{NodePlanned, false, false},
		{NodeReady, false, false},
		{NodeRunning, true, false},
		{NodeInReview, true, false},
		{NodeGating, true, false},
		{NodeQueued, true, false},
		{NodeIntegrating, true, true},
		{NodeIntegrated, false, false},
		{NodeBlocked, false, false},
		{NodeFailed, false, false},
		{NodeCancelled, false, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.state), func(t *testing.T) {
			if got := HoldsSlot(tt.state); got != tt.slot {
				t.Errorf("HoldsSlot = %v, want %v", got, tt.slot)
			}
			if got := HoldsMergeQueue(tt.state); got != tt.queue {
				t.Errorf("HoldsMergeQueue = %v, want %v", got, tt.queue)
			}
		})
	}
}

func TestDeadlock(t *testing.T) {
	node := func(s NodeState, areas ...string) GraphNode { return GraphNode{State: s, Areas: areas} }
	tests := []struct {
		name  string
		nodes map[string]GraphNode
		want  Impasse
		ok    bool
	}{
		{"queued and blocked share an area", map[string]GraphNode{"1": node(NodeBlocked, "app", "config"), "2": node(NodeQueued, "config")},
			Impasse{Queued: []string{"2"}, Blocked: []string{"1"}, Areas: []string{"config"}}, true},
		{"no area in common", map[string]GraphNode{"1": node(NodeBlocked, "app"), "2": node(NodeQueued, "config")}, Impasse{}, false},
		{"only the shared area in common", map[string]GraphNode{"1": node(NodeBlocked, SharedArea), "2": node(NodeQueued, SharedArea)}, Impasse{}, false},
		{"a node is in work", map[string]GraphNode{"1": node(NodeBlocked, "config"), "2": node(NodeQueued, "config"), "3": node(NodeRunning, "x")}, Impasse{}, false},
		{"a ready node can be dispatched", map[string]GraphNode{"1": node(NodeBlocked, "config"), "2": node(NodeQueued, "config"), "3": node(NodeReady, "x")}, Impasse{}, false},
		{"queued with nothing blocked", map[string]GraphNode{"2": node(NodeQueued, "config")}, Impasse{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for id, n := range tt.nodes {
				n.ID = id
				tt.nodes[id] = n
			}
			got, ok := Graph{Nodes: tt.nodes}.Deadlock(2)
			if ok != tt.ok || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Deadlock = %+v, %v; want %+v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

// A node waits for an area when it is queued behind a node in work, or ready
// (or planned with its dependencies met) behind a node that takes areas.
func TestWaitingForArea(t *testing.T) {
	node := func(s NodeState, areas ...string) GraphNode { return GraphNode{State: s, Areas: areas} }
	tests := []struct {
		name  string
		nodes map[string]GraphNode
		want  []AreaWait
	}{
		{"queued behind a running node", map[string]GraphNode{"1": node(NodeRunning, "app", "db"), "2": node(NodeQueued, "db", "web")},
			[]AreaWait{{Node: "2", Areas: []string{"db"}, Held: []string{"1"}}}},
		{"ready behind a blocked node", map[string]GraphNode{"1": node(NodeBlocked, "app"), "2": node(NodeReady, "app")},
			[]AreaWait{{Node: "2", Areas: []string{"app"}, Held: []string{"1"}}}},
		{"planned with no dependency waits as ready", map[string]GraphNode{"1": node(NodeRunning, "app"), "2": node(NodePlanned, "app")},
			[]AreaWait{{Node: "2", Areas: []string{"app"}, Held: []string{"1"}}}},
		{"queued nodes do not hold each other", map[string]GraphNode{"1": node(NodeQueued, "app"), "2": node(NodeQueued, "app")}, nil},
		{"no area in common", map[string]GraphNode{"1": node(NodeRunning, "app"), "2": node(NodeQueued, "web")}, nil},
		{"the shared area never counts", map[string]GraphNode{"1": node(NodeRunning, SharedArea), "2": node(NodeQueued, SharedArea)}, nil},
		{"two holders", map[string]GraphNode{"1": node(NodeRunning, "a"), "2": node(NodeGating, "b"), "3": node(NodeReady, "a", "b")},
			[]AreaWait{{Node: "3", Areas: []string{"a", "b"}, Held: []string{"1", "2"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (Graph{Nodes: tt.nodes}).WaitingForArea(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
