// Package flowgraph_rehearse rehearses a Flowgraph's Device-to-Device network
// connectivity in net/sim before a revision is applied to live Devices.
package flowgraph_rehearse

import (
	"context"
	"maps"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/sim/graph"
	"github.com/s4wave/spacewave/net/sim/simulate"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

// Result summarizes one net/sim Flowgraph network rehearsal.
type Result struct {
	// Checks lists every inter-Device connection checked in connection ID order.
	Checks []RouteCheck
}

// OK reports whether every checked inter-Device connection succeeded.
func (r *Result) OK() bool {
	for _, c := range r.Checks {
		if !c.Reachable {
			return false
		}
	}
	return true
}

// RehearseNetwork instantiates one net/sim peer per Device placed in snapshot,
// wires them according to topology, and verifies connectivity for every
// Flowgraph connection whose endpoints are placed on distinct Devices.
func RehearseNetwork(
	ctx context.Context,
	le *logrus.Entry,
	snapshot *s4wave_flowgraph.FlowgraphSnapshot,
	topology Topology,
) (*Result, error) {
	// Collect every distinct Device referenced by a Device placement edge.
	if le == nil {
		le = logrus.NewEntry(logrus.New())
	}
	nodeDevice := make(map[string]string)
	devices := make(map[string]struct{})
	for _, nodeID := range slices.Sorted(maps.Keys(snapshot.GetPlacements())) {
		for _, p := range snapshot.GetPlacements()[nodeID].GetCopies() {
			if p.GetKind() == s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE && p.GetObjectKey() != "" {
				nodeDevice[nodeID] = p.GetObjectKey()
				devices[p.GetObjectKey()] = struct{}{}
				break
			}
		}
	}

	// Build the net/sim peer graph and LAN topology.
	simGraph := graph.NewGraph()
	lans := make(map[string]*graph.LAN)
	getLAN := func(name string) *graph.LAN {
		// Return an existing LAN by name or add a new simulated LAN.
		if name == "" {
			name = "default"
		}
		if lan, ok := lans[name]; ok {
			return lan
		}
		lan := graph.AddLAN(simGraph)
		lans[name] = lan
		return lan
	}
	peers := make(map[string]*graph.Peer, len(devices))
	for _, devKey := range slices.Sorted(maps.Keys(devices)) {
		p, err := graph.GenerateAddPeer(ctx, simGraph)
		if err != nil {
			return nil, errors.Wrapf(err, "add simulated peer for %q", devKey)
		}
		peers[devKey] = p
		getLAN(topology.DeviceLAN[devKey]).AddPeer(simGraph, p)
	}
	for _, link := range topology.LANLinks {
		a, b := getLAN(link[0]), getLAN(link[1])
		a.AddConnectionToLAN(simGraph, b)
	}

	// Start the in-process simulator when at least one Device peer exists.
	res := &Result{}
	if len(peers) == 0 {
		return res, nil
	}
	sim, err := simulate.NewSimulator(ctx, le, simGraph)
	if err != nil {
		return nil, errors.Wrap(err, "start net/sim simulator")
	}
	defer sim.Close()

	// Test connectivity for every connection spanning two distinct Devices.
	conns := snapshot.GetState().GetConnections()
	for _, cid := range slices.Sorted(maps.Keys(conns)) {
		conn := conns[cid]
		fromDev := nodeDevice[conn.GetOutputNode()]
		toDev := nodeDevice[conn.GetInputNode()]
		if fromDev == "" || toDev == "" || fromDev == toDev {
			continue
		}
		check := RouteCheck{ConnectionID: cid, FromDevice: fromDev, ToDevice: toDev}
		pFrom := sim.GetPeerByID(peers[fromDev].GetPeerID())
		pTo := sim.GetPeerByID(peers[toDev].GetPeerID())
		if err := pFrom.TestConnectivity(ctx, pTo); err != nil {
			check.Reachable = false
			check.Error = err.Error()
		} else {
			check.Reachable = true
		}
		res.Checks = append(res.Checks, check)
	}
	return res, nil
}
