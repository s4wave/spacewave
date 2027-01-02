//go:build !js

package s4wave_flowgraph_test

import (
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// buildChainSnapshot constructs a FlowgraphSnapshot with n TCP/Local Port node
// pairs connected in sequence so bulk edits and status reads scale cleanly.
func buildChainSnapshot(n int) (*flowgraph.FlowgraphSnapshot, []string) {
	nodes := make(map[string]*flowgraph.FlowgraphNode, 2*n)
	conns := make(map[string]*flowgraph.FlowgraphConnection, n)
	removeIDs := make([]string, 0, n)
	for i := range n {
		idx := strconv.Itoa(i)
		srcID := "src-" + idx
		dstID := "dst-" + idx
		nodes[srcID] = &flowgraph.FlowgraphNode{
			TypeId: flowgraph.TCPPortNodeTypeID,
			Ports: []*flowgraph.FlowgraphPort{{
				Name:      "stream",
				Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
				TypeId:    "stream",
			}},
		}
		nodes[dstID] = &flowgraph.FlowgraphNode{
			TypeId: flowgraph.LocalPortNodeTypeID,
			Ports: []*flowgraph.FlowgraphPort{{
				Name:      "stream",
				Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
				TypeId:    "stream",
			}},
		}
		conns["c-"+idx] = &flowgraph.FlowgraphConnection{
			OutputNode: srcID,
			OutputPort: "stream",
			InputNode:  dstID,
			InputPort:  "stream",
		}
		removeIDs = append(removeIDs, srcID)
	}
	return &flowgraph.FlowgraphSnapshot{
		State: &flowgraph.Flowgraph{
			Name:        "bench-chain",
			Nodes:       nodes,
			Connections: conns,
		},
		Revision: 1,
	}, removeIDs
}

// TestBulkNodeRemovalAndBrokenConnections verifies that removing many managed
// nodes in one edit removes all incident connections, records every orphaned
// user monitor, and clears all of them when the monitors are rewired in bulk.
func TestBulkNodeRemovalAndBrokenConnections(t *testing.T) {
	// Seed a Flowgraph with 12 managed source nodes wired to 12 user monitor nodes.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := tb.WorldState
	const graphKey = "flowgraph/bulk-broken"
	if _, _, err := ws.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "bulk"}, ""); err != nil {
		t.Fatalf("create flowgraph: %v", err)
	}
	const count = 12
	setNodes := make(map[string]*flowgraph.FlowgraphNode, 2*count+1)
	setConns := make(map[string]*flowgraph.FlowgraphConnection, count)
	removeManaged := make([]string, 0, count)
	setNodes["replacement"] = &flowgraph.FlowgraphNode{
		TypeId: flowgraph.TCPPortNodeTypeID,
		Ports: []*flowgraph.FlowgraphPort{{
			Name:      "stream",
			Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    "stream",
		}},
	}
	for i := range count {
		idx := strconv.Itoa(i)
		srcID := "managed-" + idx
		dstID := "monitor-" + idx
		setNodes[srcID] = &flowgraph.FlowgraphNode{
			TypeId: flowgraph.TCPPortNodeTypeID,
			Parameters: map[string]string{
				flowgraph.ParamOwner: "controller-a",
			},
			Ports: []*flowgraph.FlowgraphPort{{
				Name:      "stream",
				Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
				TypeId:    "stream",
			}},
		}
		setNodes[dstID] = &flowgraph.FlowgraphNode{
			TypeId: flowgraph.LocalPortNodeTypeID,
			Ports: []*flowgraph.FlowgraphPort{{
				Name:      "stream",
				Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
				TypeId:    "stream",
			}},
		}
		setConns["c-"+idx] = &flowgraph.FlowgraphConnection{
			OutputNode: srcID,
			OutputPort: "stream",
			InputNode:  dstID,
			InputPort:  "stream",
		}
		removeManaged = append(removeManaged, srcID)
	}
	if _, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		SetNodes:       setNodes,
		SetConnections: setConns,
	}); err != nil {
		t.Fatalf("seed graph: %v", err)
	}

	// Remove all managed source nodes in one update and verify all broken records exist.
	afterRemove, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		RemoveNodeIds: removeManaged,
	})
	if err != nil {
		t.Fatalf("remove managed nodes: %v", err)
	}
	if len(afterRemove.GetState().GetConnections()) != 0 {
		t.Fatalf("remaining connections = %d, want 0", len(afterRemove.GetState().GetConnections()))
	}
	broken, err := flowgraph.ReadBrokenConnections(ctx, ws, graphKey)
	if err != nil {
		t.Fatalf("ReadBrokenConnections: %v", err)
	}
	if len(broken) != count {
		t.Fatalf("broken connections = %d, want %d", len(broken), count)
	}

	// Rewire every monitor to replacement in one update and verify all broken records clear.
	rewire := make(map[string]*flowgraph.FlowgraphConnection, count)
	for i := range count {
		idx := strconv.Itoa(i)
		rewire["r-"+idx] = &flowgraph.FlowgraphConnection{
			OutputNode: "replacement",
			OutputPort: "stream",
			InputNode:  "monitor-" + idx,
			InputPort:  "stream",
		}
	}
	if _, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		SetConnections: rewire,
	}); err != nil {
		t.Fatalf("rewire monitors: %v", err)
	}
	broken, err = flowgraph.ReadBrokenConnections(ctx, ws, graphKey)
	if err != nil {
		t.Fatalf("ReadBrokenConnections after rewire: %v", err)
	}
	if len(broken) != 0 {
		t.Fatalf("broken connections after rewire = %d, want 0", len(broken))
	}
}

// BenchmarkApplyFlowgraphEditRemoveNodes measures removing n nodes with n
// incident connections in a single ApplyFlowgraphEdit call at n and 10n.
func BenchmarkApplyFlowgraphEditRemoveNodes(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			ctx := b.Context()
			prev, removeIDs := buildChainSnapshot(n)
			req := &flowgraph.UpdateFlowgraphRequest{RemoveNodeIds: removeIDs}
			b.ResetTimer()
			for b.Loop() {
				next, err := flowgraph.ApplyFlowgraphEdit(ctx, nil, nil, "", prev, req)
				if err != nil {
					b.Fatal(err)
				}
				if len(next.GetState().GetConnections()) != 0 {
					b.Fatalf("remaining connections = %d", len(next.GetState().GetConnections()))
				}
			}
		})
	}
}

// BenchmarkUpdateFlowgraphBrokenConnections measures bulk managed-node removal
// and bulk monitor rewiring through UpdateFlowgraph at n and 10n.
func BenchmarkUpdateFlowgraphBrokenConnections(b *testing.B) {
	for _, n := range []int{50, 500} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			// Prepare one graph setup reused by every benchmark iteration via transactions.
			ctx := b.Context()
			tb := world_testbed.MustDefault(b, ctx)
			const graphKey = "flowgraph/bench-broken"
			if _, _, err := tb.WorldState.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "bench"}, ""); err != nil {
				b.Fatal(err)
			}
			setNodes := make(map[string]*flowgraph.FlowgraphNode, 2*n+1)
			setConns := make(map[string]*flowgraph.FlowgraphConnection, n)
			removeIDs := make([]string, 0, n)
			rewireConns := make(map[string]*flowgraph.FlowgraphConnection, n)
			setNodes["rep"] = &flowgraph.FlowgraphNode{
				TypeId: flowgraph.TCPPortNodeTypeID,
				Ports: []*flowgraph.FlowgraphPort{{
					Name:      "stream",
					Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
					TypeId:    "stream",
				}},
			}
			for i := range n {
				idx := strconv.Itoa(i)
				srcID := "m-" + idx
				dstID := "u-" + idx
				setNodes[srcID] = &flowgraph.FlowgraphNode{
					TypeId:     flowgraph.TCPPortNodeTypeID,
					Parameters: map[string]string{flowgraph.ParamOwner: "ctrl"},
					Ports: []*flowgraph.FlowgraphPort{{
						Name:      "stream",
						Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
						TypeId:    "stream",
					}},
				}
				setNodes[dstID] = &flowgraph.FlowgraphNode{
					TypeId: flowgraph.LocalPortNodeTypeID,
					Ports: []*flowgraph.FlowgraphPort{{
						Name:      "stream",
						Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
						TypeId:    "stream",
					}},
				}
				setConns["c-"+idx] = &flowgraph.FlowgraphConnection{
					OutputNode: srcID,
					OutputPort: "stream",
					InputNode:  dstID,
					InputPort:  "stream",
				}
				rewireConns["r-"+idx] = &flowgraph.FlowgraphConnection{
					OutputNode: "rep",
					OutputPort: "stream",
					InputNode:  dstID,
					InputPort:  "stream",
				}
				removeIDs = append(removeIDs, srcID)
			}
			if _, err := flowgraph.UpdateFlowgraph(ctx, tb.WorldState, graphKey, &flowgraph.UpdateFlowgraphRequest{
				SetNodes:       setNodes,
				SetConnections: setConns,
			}); err != nil {
				b.Fatal(err)
			}
			removeReq := &flowgraph.UpdateFlowgraphRequest{RemoveNodeIds: removeIDs}
			rewireReq := &flowgraph.UpdateFlowgraphRequest{SetConnections: rewireConns}

			// Measure remove + rewire inside a discarded write transaction per iteration.
			b.ResetTimer()
			for b.Loop() {
				tx, err := tb.Engine.NewTransaction(ctx, true)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := flowgraph.UpdateFlowgraph(ctx, tx, graphKey, removeReq); err != nil {
					tx.Discard()
					b.Fatal(err)
				}
				if _, err := flowgraph.UpdateFlowgraph(ctx, tx, graphKey, rewireReq); err != nil {
					tx.Discard()
					b.Fatal(err)
				}
				tx.Discard()
			}
		})
	}
}

// BenchmarkReadPlacementStatuses measures ReadPlacementStatuses on one Device
// hosting n placed standing nodes at n and 10n.
func BenchmarkReadPlacementStatuses(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			// Store one Device reporting capabilities for all n placed standing nodes.
			ctx := b.Context()
			tb := world_testbed.MustDefault(b, ctx)
			const graphKey, deviceKey = "flowgraph/bench-status", "devices/host"
			nodes := make(map[string]*flowgraph.FlowgraphNode, n)
			placements := make(map[string]*flowgraph.FlowgraphPlacements, n)
			caps := make([]*s4wave_device.DeviceCapability, 0, n)
			for i := range n {
				nodeID := "node-" + strconv.Itoa(i)
				nodes[nodeID] = &flowgraph.FlowgraphNode{TypeId: flowgraph.CameraNodeTypeID}
				placements[nodeID] = &flowgraph.FlowgraphPlacements{
					Copies: []*flowgraph.FlowgraphPlacement{{
						Kind:      flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
						ObjectKey: deviceKey,
					}},
				}
				caps = append(caps, &s4wave_device.DeviceCapability{
					Id:     flowgraph.NodeCapabilityID(graphKey, nodeID),
					State:  s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE,
					Detail: "ok",
				})
			}
			if _, _, err := world.AccessWorldObject(ctx, tb.WorldState, deviceKey, true, func(cursor *block.Cursor) error {
				cursor.ClearAllRefs()
				cursor.SetBlock(&s4wave_device.Device{Label: "Host", Capabilities: caps}, true)
				return nil
			}); err != nil {
				b.Fatal(err)
			}
			if err := world_types.SetObjectType(ctx, tb.WorldState, deviceKey, s4wave_device.DeviceTypeID); err != nil {
				b.Fatal(err)
			}
			snap := &flowgraph.FlowgraphSnapshot{
				State:      &flowgraph.Flowgraph{Name: "bench", Nodes: nodes},
				Placements: placements,
			}

			// Measure repeated status reads against the indexed Device.
			b.ResetTimer()
			for b.Loop() {
				statuses, err := flowgraph.ReadPlacementStatuses(ctx, tb.WorldState, graphKey, snap)
				if err != nil {
					b.Fatal(err)
				}
				if len(statuses) != n {
					b.Fatalf("statuses = %d, want %d", len(statuses), n)
				}
			}
		})
	}
}
