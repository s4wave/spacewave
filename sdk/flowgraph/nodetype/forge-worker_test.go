package flowgraph_nodetype

import (
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/pkg/errors"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// forgeWorkerNode places a Forge Worker node with the given parameters on the
// Device running as devicePeerID.
func forgeWorkerNode(devicePeerID string, parameters map[string]string) *s4wave_flowgraph.PlacedFlowgraphNode {
	return &s4wave_flowgraph.PlacedFlowgraphNode{
		FlowgraphKey: "flowgraph/main",
		NodeID:       "forge",
		DevicePeerID: devicePeerID,
		Node:         &s4wave_flowgraph.FlowgraphNode{TypeId: s4wave_flowgraph.ForgeWorkerNodeTypeID, Parameters: parameters},
	}
}

// TestForgeWorkerCapability shows a Worker in a Cluster as a forge-worker
// capability that carries the declaration, and rejects a Worker that is missing,
// outside every Cluster, or linked to another peer than the Device's.
func TestForgeWorkerCapability(t *testing.T) {
	// Create a Worker in a Cluster, a Worker outside every Cluster, and a Worker
	// in the Cluster that acts as another peer.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	devicePeer, _, devicePubKey, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	devicePeerID := devicePeer.GetPeerID().String()
	deviceKeypair, err := identity.NewKeypair(devicePubKey, "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Make a keypair for a peer other than the Device's.
	_, _, foreignPubKey, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	foreignKeypair, err := identity.NewKeypair(foreignPubKey, "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Create the Cluster and the Workers, and assign three of them to it.
	sender := devicePeer.GetPeerID()
	if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, "cluster/main", "cluster", sender, sender); err != nil {
		t.Fatal(err)
	}
	for workerKey, keypair := range map[string]*identity.Keypair{
		"worker/in":      deviceKeypair,
		"worker/out":     deviceKeypair,
		"worker/foreign": foreignKeypair,
		"worker/bare":    nil,
	} {
		var keypairs []*identity.Keypair
		if keypair != nil {
			keypairs = []*identity.Keypair{keypair}
		}
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, forge_worker.NewWorkerCreateOp(workerKey, "worker", keypairs), sender); err != nil {
			t.Fatal(err)
		}
	}
	for _, workerKey := range []string{"worker/in", "worker/foreign", "worker/bare"} {
		if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, tb.WorldState, "cluster/main", workerKey, sender); err != nil {
			t.Fatal(err)
		}
	}

	// Show the Worker in the Cluster with its declared capacity.
	valid := map[string]string{
		"worker":       " worker/in ",
		"milli_cpu":    "2000",
		"memory_bytes": "4294967296",
		"backends":     "fuse, docker",
	}
	node := forgeWorkerNode(devicePeerID, valid)
	got, err := forgeWorker{}.GetCapability(ctx, tb.WorldState, node)
	if err != nil {
		t.Fatal(err)
	}

	// Check the kind, the policy ref and the declaration the capability carries.
	if got.GetKind() != s4wave_device.DeviceCapabilityKindForgeWorker {
		t.Fatalf("kind = %q, want %q", got.GetKind(), s4wave_device.DeviceCapabilityKindForgeWorker)
	}
	if got.GetPolicy().GetLocalPolicyRef() != node.CapabilityID() {
		t.Fatalf("local policy ref = %q, want %q", got.GetPolicy().GetLocalPolicyRef(), node.CapabilityID())
	}
	declaration := got.GetWorkerDeclaration()
	if declaration.GetWorkerObjectKey() != "worker/in" || declaration.GetMilliCpu() != 2000 || declaration.GetMemoryBytes() != 4294967296 {
		t.Fatalf("declaration = %v", declaration)
	}
	if backends := declaration.GetBackends(); len(backends) != 2 || backends[0] != "docker" || backends[1] != "fuse" {
		t.Fatalf("backends = %v, want [docker fuse]", backends)
	}

	// Check the capability links to the Worker object.
	if got.GetLink().GetObjectKey() != "worker/in" || got.GetLink().GetTypeId() != forge_worker.WorkerTypeID {
		t.Fatalf("link = %v", got.GetLink())
	}

	// Reject a Worker outside every Cluster, a Worker that does not exist, and a
	// Worker whose keypairs omit the Device's peer.
	for name, tc := range map[string]struct {
		worker string
		want   string
	}{
		"unassigned": {"worker/out", "not assigned to a Cluster"},
		"missing":    {"worker/missing", "verify forge worker"},
		"foreign":    {"worker/foreign", "do not include Device peer " + strconv.Quote(devicePeerID)},
		"no keypair": {"worker/bare", "has no usable keypair"},
	} {
		parameters := maps.Clone(valid)
		parameters["worker"] = tc.worker
		if _, err := (forgeWorker{}).GetCapability(ctx, tb.WorldState, forgeWorkerNode(devicePeerID, parameters)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: GetCapability error = %v, want %q", name, err, tc.want)
		}
	}
}

// TestForgeWorkerRejectsMalformedParameters rejects each declaration whose
// parameters are missing or malformed in Compile and in GetCapability.
func TestForgeWorkerRejectsMalformedParameters(t *testing.T) {
	valid := map[string]string{"worker": "worker/in", "milli_cpu": "2000", "memory_bytes": "1073741824", "backends": "docker"}
	for name, mutate := range map[string]func(map[string]string){
		"missing worker":     func(p map[string]string) { delete(p, "worker") },
		"blank worker":       func(p map[string]string) { p["worker"] = " " },
		"missing milli_cpu":  func(p map[string]string) { delete(p, "milli_cpu") },
		"zero milli_cpu":     func(p map[string]string) { p["milli_cpu"] = "0" },
		"bad memory_bytes":   func(p map[string]string) { p["memory_bytes"] = "4GiB" },
		"missing backends":   func(p map[string]string) { delete(p, "backends") },
		"blank backend":      func(p map[string]string) { p["backends"] = "docker,," },
		"spaced backend":     func(p map[string]string) { p["backends"] = "docker host" },
		"duplicate backends": func(p map[string]string) { p["backends"] = "docker,docker" },
		"derived capability": func(p map[string]string) { p["backends"] = "docker," + forge_sandbox.CapabilityPluginBuildSandbox },
		"blank card":         func(p map[string]string) { p["cards"] = "0000:03:00.0," },
		"duplicate cards":    func(p map[string]string) { p["cards"] = "0000:03:00.0,0000:03:00.0" },
	} {
		parameters := maps.Clone(valid)
		mutate(parameters)
		bad := forgeWorkerNode("", parameters)
		if _, err := (forgeWorker{}).Compile(t.Context(), bad); err == nil {
			t.Errorf("%s: Compile accepted the declaration", name)
		}
		if _, err := (forgeWorker{}).GetCapability(t.Context(), nil, bad); err == nil {
			t.Errorf("%s: GetCapability accepted the declaration", name)
		}
	}
}

// TestForgeWorkerCardSelection offers every detected card for "all" and refuses
// a named card the host does not have, identifying the missing card.
func TestForgeWorkerCardSelection(t *testing.T) {
	detected := []*s4wave_device.GraphicsCard{{Id: "0000:03:00.0"}, {Id: "0000:04:00.0"}}
	all, err := parseForgeWorkerCards("all")
	if err != nil {
		t.Fatal(err)
	}
	if chosen, err := all.choose(detected); err != nil || len(chosen) != 2 {
		t.Fatalf("all: %v, %v", chosen, err)
	}
	named, err := parseForgeWorkerCards("0000:04:00.0, 0000:09:00.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := named.choose(detected); err == nil || !strings.Contains(err.Error(), "0000:09:00.0") || strings.Contains(err.Error(), "0000:04:00.0") {
		t.Fatalf("missing card: %v", err)
	}
	if none, err := parseForgeWorkerCards(" "); err != nil || none != nil {
		t.Fatalf("unset: %v, %v", none, err)
	}
}

// TestForgeWorkerKvmQemuHostGate verifies that forge-worker refuses to
// advertise kvm-qemu when /dev/kvm is absent or when an active desktop host
// lock blocks automated KVM admission.
func TestForgeWorkerKvmQemuHostGate(t *testing.T) {
	orig := detectKVMHost
	t.Cleanup(func() { detectKVMHost = orig })

	node := forgeWorkerNode("", map[string]string{
		"worker":       "worker/forge",
		"milli_cpu":    "4000",
		"memory_bytes": "8589934592",
		"backends":     "bwrap,kvm-qemu",
	})

	// Refuse when /dev/kvm is unavailable on the host.
	detectKVMHost = func() kvmHostProbe {
		return kvmHostProbe{goos: "linux", kvmAvailable: false}
	}
	if _, err := (forgeWorker{}).GetCapability(t.Context(), nil, node); !errors.Is(err, forge_sandbox.ErrBackendUnavailable) {
		t.Fatalf("expected ErrBackendUnavailable without /dev/kvm, got %v", err)
	}

	// Refuse when an active desktop host lock is held.
	detectKVMHost = func() kvmHostProbe {
		return kvmHostProbe{
			goos:              "linux",
			kvmAvailable:      true,
			desktopLocked:     true,
			desktopLockReason: "active desktop session",
		}
	}
	if _, err := (forgeWorker{}).GetCapability(t.Context(), nil, node); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied under desktop host lock, got %v", err)
	}
}

// TestForgeWorkerS4fsNsHostGate verifies that forge-worker refuses to advertise
// s4fs-ns on non-Linux hosts such as macOS.
func TestForgeWorkerS4fsNsHostGate(t *testing.T) {
	// Override host OS detection for the duration of this test.
	orig := detectS4fsNsGOOS
	t.Cleanup(func() { detectS4fsNsGOOS = orig })

	node := forgeWorkerNode("", map[string]string{
		"worker":       "worker/forge",
		"milli_cpu":    "4000",
		"memory_bytes": "8589934592",
		"backends":     "docker,s4fs-ns",
	})

	// Refuse advertising s4fs-ns on macOS.
	detectS4fsNsGOOS = func() string { return "darwin" }
	if _, err := (forgeWorker{}).GetCapability(t.Context(), nil, node); !errors.Is(err, forge_sandbox.ErrBackendUnavailable) {
		t.Fatalf("expected ErrBackendUnavailable for s4fs-ns on darwin, got %v", err)
	}
}
