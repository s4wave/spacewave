package flowgraph_rehearse

import (
	"context"
	"testing"
	"time"

	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

// TestRehearseNetworkDetectsBrokenRouteBeforeApply verifies that rehearsing a
// Flowgraph in net/sim passes when placed Devices are connected across LANs
// and catches a broken route when a Device is partitioned on an isolated LAN.
func TestRehearseNetworkDetectsBrokenRouteBeforeApply(t *testing.T) {
	// Build a Flowgraph connecting a local-port on laptop to a tcp-port on thumper.
	snap := &s4wave_flowgraph.FlowgraphSnapshot{
		State: &s4wave_flowgraph.Flowgraph{
			Name: "Port Forward",
			Nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"laptop-port": {TypeId: "local-port"},
				"thumper-tcp": {TypeId: "tcp-port"},
			},
			Connections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"forward-8080": {
					OutputNode: "laptop-port",
					OutputPort: "stream",
					InputNode:  "thumper-tcp",
					InputPort:  "stream",
				},
			},
		},
		Placements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
			"laptop-port": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{
				{Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/laptop"},
			}},
			"thumper-tcp": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{
				{Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/thumper"},
			}},
		},
	}
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)

	// Connected LANs pass rehearsal.
	okCtx, cancelOK := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelOK()
	res, err := RehearseNetwork(okCtx, le, snap, Topology{
		DeviceLAN: map[string]string{"device/laptop": "home", "device/thumper": "lab"},
		LANLinks:  [][2]string{{"home", "lab"}},
	})
	if err != nil {
		t.Fatalf("RehearseNetwork(connected): %v", err)
	}
	if !res.OK() || len(res.Checks) != 1 {
		t.Fatalf("connected rehearsal = %+v, want 1 reachable route", res)
	}

	// Disconnected LANs catch the broken route before the revision reaches live Devices.
	badCtx, cancelBad := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancelBad()
	badRes, err := RehearseNetwork(badCtx, le, snap, Topology{
		DeviceLAN: map[string]string{"device/laptop": "home", "device/thumper": "isolated"},
	})
	if err != nil {
		t.Fatalf("RehearseNetwork(isolated): %v", err)
	}
	if badRes.OK() || len(badRes.Checks) != 1 || badRes.Checks[0].ConnectionID != "forward-8080" {
		t.Fatalf("isolated rehearsal = %+v, want unreachable forward-8080", badRes)
	}
}
