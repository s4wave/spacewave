package flowgraph_nodetype

import (
	"strings"
	"testing"

	"github.com/s4wave/spacewave/core/oshost"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestOSHostNodeTypeReadinessAndCapability verifies that the os-host Flowgraph
// node fails closed when Bubblewrap or toolroots are missing, and advertises
// the verified Space-scoped os-host capability when ready.
func TestOSHostNodeTypeReadinessAndCapability(t *testing.T) {
	// Refuse compilation and capability advertisement when readiness is incomplete.
	const spaceID = "01ma72avpxsrv258dne8q9nbqb"
	node := &s4wave_flowgraph.PlacedFlowgraphNode{
		SpaceID:      spaceID,
		FlowgraphKey: "flowgraphs/main",
		NodeID:       "linux-os-host",
		Node:         &s4wave_flowgraph.FlowgraphNode{TypeId: s4wave_flowgraph.OSHostNodeTypeID},
	}
	unreadyNT := osHost{
		probe: func() oshost.HostReadiness {
			return oshost.HostReadiness{
				BwrapAvailable:  false,
				ReadinessDetail: "bwrap binary not found on PATH",
			}
		},
	}
	if _, err := unreadyNT.Compile(t.Context(), node); err == nil || !strings.Contains(err.Error(), "bwrap") {
		t.Fatalf("Compile without bwrap = %v, want bwrap error", err)
	}
	if _, err := unreadyNT.GetCapability(t.Context(), nil, node); err == nil || !strings.Contains(err.Error(), "bwrap") {
		t.Fatalf("GetCapability without bwrap = %v, want bwrap error", err)
	}

	// Succeed and advertise Space-scoped protocol and readiness when fully configured.
	nt := osHost{
		probe: func() oshost.HostReadiness {
			return oshost.HostReadiness{
				BwrapAvailable: true,
				AuthoringReady: true,
				SourcesReady:   true,
				BuildReady:     true,
			}
		},
	}

	compiled, err := nt.Compile(t.Context(), node)
	if err != nil {
		t.Fatalf("Compile when ready failed: %v", err)
	}
	conf, ok := compiled[osHostEntry].(*oshost.Config)
	if !ok || conf.GetSpaceId() != spaceID {
		t.Fatalf("compiled config = %#v, want space %q", compiled, spaceID)
	}

	cap, err := nt.GetCapability(t.Context(), nil, node)
	if err != nil {
		t.Fatalf("GetCapability when ready failed: %v", err)
	}
	cap.Id = node.CapabilityID()
	cap.State = s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE
	if !s4wave_device.DeviceCapabilityIsSelectableOSHost(cap, spaceID) {
		t.Fatalf("expected capability to be selectable os-host for %q: %+v", spaceID, cap)
	}
	if s4wave_device.DeviceCapabilityIsSelectableOSHost(cap, "other-space") {
		t.Fatal("capability must not match a different Space ID")
	}
}
