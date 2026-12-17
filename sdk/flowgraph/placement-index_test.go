package s4wave_flowgraph

import "testing"

// TestWantsPlacement checks which node states make a graph a placement candidate.
func TestWantsPlacement(t *testing.T) {
	// Describe nodes by their requirements, step and copies.
	waiting := func(replicas uint32) *FlowgraphNode {
		return &FlowgraphNode{TypeId: "fixture", RequirementsPresence: &FlowgraphNode_Requirements{Requirements: &FlowgraphRequirements{Replicas: replicas}}}
	}
	copies := func(n int) map[string]*FlowgraphPlacements {
		group := &FlowgraphPlacements{}
		for range n {
			group.Copies = append(group.Copies, &FlowgraphPlacement{})
		}
		return map[string]*FlowgraphPlacements{"n": group}
	}
	step := waiting(1)
	step.StepPresence = &FlowgraphNode_Step{Step: &FlowgraphStep{Prompt: "run"}}
	cases := []struct {
		name       string
		node       *FlowgraphNode
		placements map[string]*FlowgraphPlacements
		want       bool
	}{
		{"unplaced", waiting(1), nil, true},
		{"unset count means one", waiting(0), copies(1), false},
		{"below the count", waiting(3), copies(2), true},
		{"at the count", waiting(2), copies(2), false},
		{"above the count awaits a trim", waiting(1), copies(2), true},
		{"no requirements", &FlowgraphNode{TypeId: "fixture"}, nil, false},
		{"a step", step, nil, false},
		{"the step node type", &FlowgraphNode{TypeId: StepNodeTypeID, RequirementsPresence: waiting(1).RequirementsPresence}, nil, false},
	}

	// Check each case.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := &Flowgraph{Nodes: map[string]*FlowgraphNode{"n": tc.node}}
			if got := WantsPlacement(state, tc.placements); got != tc.want {
				t.Fatalf("WantsPlacement = %v, want %v", got, tc.want)
			}
		})
	}
	if WantsPlacement(&Flowgraph{}, nil) {
		t.Fatal("an empty graph wants a placement")
	}
}
