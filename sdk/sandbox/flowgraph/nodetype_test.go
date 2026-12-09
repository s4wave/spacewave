package s4wave_sandbox_flowgraph

import (
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestSandboxFlowgraphNodeRequirements verifies that BuildNode and
// RequirementsFromSpec emit CPU, memory, backend, and GPU cards for Forge
// Worker placement and that NodeType.Compile rejects invalid bindings.
func TestSandboxFlowgraphNodeRequirements(t *testing.T) {
	// Build a GPU-enabled KVM desktop SandboxSpec and derive its standing node.
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_OsRelease{
				OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/release/spacewave-os"},
			},
		},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		Entrypoint:     []string{"/sbin/init"},
		MilliCpu:       6000,
		MemoryBytes:    8 * 1024 * 1024 * 1024,
		Capabilities: &forge_sandbox.HardwareCapabilities{
			GuiWayland:      true,
			SnapshotRestore: true,
			GpuCards:        &s4wave_device.GraphicsCardRequest{Count: 1},
		},
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{Accel: "kvm"},
		},
	}
	node, err := BuildNode("sandbox/thumper-desktop", spec, 1, map[string]string{"gpu": "amd"})
	if err != nil {
		t.Fatalf("BuildNode: %v", err)
	}

	// Verify emitted FlowgraphRequirements carry CPU, memory, backend, and GPU cards.
	reqs := node.GetRequirements()
	if reqs.GetMilliCpu() != 6000 || reqs.GetMemoryBytes() != 8*1024*1024*1024 {
		t.Fatalf("unexpected CPU/memory requirements: %#v", reqs)
	}
	if reqs.GetRuntimeBackend() != forge_sandbox.BackendKvmQemu {
		t.Fatalf("runtime_backend = %q, want %q", reqs.GetRuntimeBackend(), forge_sandbox.BackendKvmQemu)
	}
	if reqs.GetCards() == nil || reqs.GetCards().GetCount() != 1 {
		t.Fatalf("cards = %#v, want count 1", reqs.GetCards())
	}
	if reqs.GetMatchLabels()["gpu"] != "amd" {
		t.Fatalf("match_labels = %v", reqs.GetMatchLabels())
	}

	// Verify Compile accepts the valid node and rejects missing bindings or unknown backends.
	var nt NodeType
	if _, err := nt.Compile(t.Context(), &s4wave_flowgraph.PlacedFlowgraphNode{Node: node}); err != nil {
		t.Fatalf("Compile(valid): %v", err)
	}
	invalid := &s4wave_flowgraph.FlowgraphNode{
		TypeId:     NodeTypeID,
		ObjectKey:  "sandbox/bad",
		Parameters: map[string]string{ParamBackend: "unknown-backend"},
	}
	if _, err := nt.Compile(t.Context(), &s4wave_flowgraph.PlacedFlowgraphNode{Node: invalid}); err == nil {
		t.Fatalf("Compile(unknown backend) succeeded, want error")
	}
	unbound := &s4wave_flowgraph.FlowgraphNode{TypeId: NodeTypeID}
	if _, err := nt.Compile(t.Context(), &s4wave_flowgraph.PlacedFlowgraphNode{Node: unbound}); err == nil {
		t.Fatalf("Compile(unbound) succeeded, want error")
	}
}
