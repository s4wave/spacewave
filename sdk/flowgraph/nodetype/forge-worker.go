package flowgraph_nodetype

import (
	"context"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

const (
	// forgeWorkerWorkerParameter identifies the parameter holding the
	// object key of the Forge Worker the Device hosts.
	forgeWorkerWorkerParameter = "worker"
	// forgeWorkerMilliCPUParameter identifies the parameter holding the
	// declared CPU in milli-cores.
	forgeWorkerMilliCPUParameter = "milli_cpu"
	// forgeWorkerMemoryBytesParameter identifies the parameter holding the
	// declared memory in bytes.
	forgeWorkerMemoryBytesParameter = "memory_bytes"
	// forgeWorkerBackendsParameter identifies the parameter holding the
	// comma separated runtime backends the Worker supports.
	forgeWorkerBackendsParameter = "backends"
	// forgeWorkerCardsParameter identifies the parameter selecting the
	// host's graphics cards the Worker offers: a comma separated list of
	// PCI addresses, or "all". An unset parameter offers no cards, since
	// lending a card is the operator's choice.
	forgeWorkerCardsParameter = "cards"
	// forgeWorkerAllCards selects every graphics card the host has.
	forgeWorkerAllCards = "all"
)

// sysfsRoot is the host's sysfs, where graphics cards are detected.
const sysfsRoot = "/sys"

// kvmHostProbe summarizes local Linux /dev/kvm accessibility and desktop host
// lock state without importing native-only OS runtime packages.
type kvmHostProbe struct {
	// goos is the host operating system name.
	goos string
	// kvmAvailable reports whether /dev/kvm is openable read/write.
	kvmAvailable bool
	// desktopLocked reports whether an active desktop host lock blocks KVM.
	desktopLocked bool
	// desktopLockReason describes why desktopLocked is true.
	desktopLockReason string
}

// detectKVMHost probes local Linux /dev/kvm access and desktop host locks when
// a forge-worker node advertises the kvm-qemu backend.
var detectKVMHost = probeLocalKVMHost

// detectS4fsNsGOOS reports the host operating system when a forge-worker node
// advertises the s4fs-ns backend.
var detectS4fsNsGOOS = func() string { return runtime.GOOS }

// probeLocalKVMHost checks /dev/kvm read/write access and
// SPACEWAVE_DESKTOP_HOST_LOCK using standard library calls so this package
// stays GoScript-compatible.
func probeLocalKVMHost() kvmHostProbe {
	// Check Linux /dev/kvm read/write accessibility.
	probe := kvmHostProbe{goos: runtime.GOOS}
	if runtime.GOOS == "linux" {
		if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err == nil {
			_ = f.Close()
			probe.kvmAvailable = true
		}
	}

	// Check SPACEWAVE_DESKTOP_HOST_LOCK for an active interactive desktop lock.
	val := strings.TrimSpace(os.Getenv("SPACEWAVE_DESKTOP_HOST_LOCK"))
	if val == "" || val == "0" || strings.EqualFold(val, "false") {
		return probe
	}
	if val == "1" || strings.EqualFold(val, "true") {
		probe.desktopLocked = true
		probe.desktopLockReason = "active desktop host lock (SPACEWAVE_DESKTOP_HOST_LOCK)"
		return probe
	}
	if _, err := os.Stat(val); err == nil { //nolint:gosec // operator-configured lock file path from SPACEWAVE_DESKTOP_HOST_LOCK
		probe.desktopLocked = true
		probe.desktopLockReason = "active desktop host lock file present: " + val
	}
	return probe
}

// forgeWorker declares the Forge Worker its Device hosts and the capacity the
// Worker offers. It compiles to no entries: the Worker runs in the plugin
// process, which reads the declaration from the Device's accepted node. A
// Device keeps one Forge Worker.
type forgeWorker struct{}

// GetDisplayName returns the name shown for the node type.
func (forgeWorker) GetDisplayName() string {
	return "Forge Worker"
}

// GetPorts returns no ports, since the Worker takes work from its Cluster.
func (forgeWorker) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return nil
}

// GetConfigIDs returns no config IDs, since a Forge Worker compiles to no
// entries.
func (forgeWorker) GetConfigIDs() []string {
	return nil
}

// Compile validates the node's parameters and compiles to no entries.
func (forgeWorker) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	if _, err := forgeWorkerDeclaration(node.Node); err != nil {
		return nil, err
	}
	_, err := parseForgeWorkerCards(node.Node.GetParameters()[forgeWorkerCardsParameter])
	return nil, err
}

// GetCapability returns the forge-worker capability that carries the declared
// capacity. It rejects a Worker that is not in the World, cannot receive work
// from a Cluster, or has no keypair for the Device's peer.
func (forgeWorker) GetCapability(
	ctx context.Context,
	ws world.WorldState,
	node *s4wave_flowgraph.PlacedFlowgraphNode,
) (*s4wave_device.DeviceCapability, error) {
	// Read the declaration from the node's parameters.
	declaration, err := forgeWorkerDeclaration(node.Node)
	if err != nil {
		return nil, err
	}

	// Verify Linux host support before advertising the s4fs-ns backend.
	if slices.Contains(declaration.GetBackends(), forge_sandbox.BackendS4fsNs) {
		if hostGOOS := detectS4fsNsGOOS(); hostGOOS != "linux" {
			return nil, errors.Wrapf(
				forge_sandbox.ErrBackendUnavailable,
				"cannot advertise %s on %s; Linux namespaces are required",
				forge_sandbox.BackendS4fsNs,
				hostGOOS,
			)
		}
	}

	// Verify Linux /dev/kvm availability and respect active desktop host locks
	// before advertising the kvm-qemu backend.
	if slices.Contains(declaration.GetBackends(), forge_sandbox.BackendKvmQemu) {
		hostCaps := detectKVMHost()
		if hostCaps.desktopLocked {
			return nil, errors.Wrapf(
				forge_sandbox.ErrPolicyDenied,
				"cannot advertise %s while desktop host lock is active: %s",
				forge_sandbox.BackendKvmQemu,
				hostCaps.desktopLockReason,
			)
		}
		if hostCaps.goos != "linux" || !hostCaps.kvmAvailable {
			return nil, errors.Wrapf(
				forge_sandbox.ErrBackendUnavailable,
				"cannot advertise %s without accessible Linux /dev/kvm",
				forge_sandbox.BackendKvmQemu,
			)
		}
	}

	// Offer the host's cards the node selects. The Device's own reconciler
	// calls GetCapability, so the detected cards are this host's.
	selection, err := parseForgeWorkerCards(node.Node.GetParameters()[forgeWorkerCardsParameter])
	if err != nil {
		return nil, err
	}
	if selection != nil {
		detected, err := s4wave_device.DetectGraphicsCards(os.DirFS(sysfsRoot))
		if err != nil {
			return nil, errors.Wrap(err, "detect graphics cards")
		}
		if declaration.Cards, err = selection.choose(detected); err != nil {
			return nil, err
		}
	}

	// Require the Worker to exist in a Cluster and to act as this Device's peer
	// before the plugin hosts it.
	if err := verifyForgeWorkerLink(ctx, ws, declaration.GetWorkerObjectKey()); err != nil {
		return nil, err
	}
	if err := verifyForgeWorkerPeer(ctx, ws, declaration.GetWorkerObjectKey(), node.DevicePeerID); err != nil {
		return nil, err
	}
	return &s4wave_device.DeviceCapability{
		Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
		Label: "Forge Worker",
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: node.CapabilityID(),
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
		Link: &s4wave_device.DeviceCapabilityLink{
			ObjectKey: declaration.GetWorkerObjectKey(),
			TypeId:    forge_worker.WorkerTypeID,
		},
		WorkerDeclaration: declaration,
	}, nil
}

// forgeWorkerDeclaration returns the declaration the node's parameters make, or
// an error identifying the parameter that is missing or malformed.
func forgeWorkerDeclaration(node *s4wave_flowgraph.FlowgraphNode) (*s4wave_device.ForgeWorkerDeclaration, error) {
	// Read the parameters the declaration comes from.
	params := node.GetParameters()

	// Require the Worker the Device hosts.
	workerObjectKey := strings.TrimSpace(params[forgeWorkerWorkerParameter])
	if workerObjectKey == "" {
		return nil, errors.Errorf("parameter %q is required", forgeWorkerWorkerParameter)
	}

	// Require the capacity the Worker offers.
	milliCPU, err := strconv.ParseUint(strings.TrimSpace(params[forgeWorkerMilliCPUParameter]), 10, 64)
	if err != nil || milliCPU == 0 {
		return nil, errors.Errorf("parameter %q must be a positive integer", forgeWorkerMilliCPUParameter)
	}
	memoryBytes, err := strconv.ParseUint(strings.TrimSpace(params[forgeWorkerMemoryBytesParameter]), 10, 64)
	if err != nil || memoryBytes == 0 {
		return nil, errors.Errorf("parameter %q must be a positive integer", forgeWorkerMemoryBytesParameter)
	}

	// Require at least one runtime backend, each named once. Sort them so the
	// order the node lists them in does not change the declaration. A
	// duplicate then sits beside its twin.
	var backends []string
	for backend := range strings.SplitSeq(params[forgeWorkerBackendsParameter], ",") {
		backend = strings.TrimSpace(backend)
		if backend == "" || strings.ContainsAny(backend, " \t\r\n") {
			return nil, errors.Errorf("parameter %q must list backends separated by commas", forgeWorkerBackendsParameter)
		}
		if backend == forge_sandbox.CapabilityPluginBuildSandbox {
			return nil, errors.Errorf("parameter %q cannot declare derived capability %q", forgeWorkerBackendsParameter, forge_sandbox.CapabilityPluginBuildSandbox)
		}
		backends = append(backends, backend)
	}
	slices.Sort(backends)
	for i := 1; i < len(backends); i++ {
		if backends[i] == backends[i-1] {
			return nil, errors.Errorf("parameter %q lists backend %q twice", forgeWorkerBackendsParameter, backends[i])
		}
	}
	return &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: workerObjectKey,
		MilliCpu:        milliCPU,
		MemoryBytes:     memoryBytes,
		Backends:        backends,
	}, nil
}

// forgeWorkerCards is the set of host cards a forge-worker node offers: every
// card, or the cards with the listed PCI addresses.
type forgeWorkerCards struct {
	all bool
	ids []string
}

// parseForgeWorkerCards parses the cards parameter, returning nil when it
// offers no card.
func parseForgeWorkerCards(value string) (*forgeWorkerCards, error) {
	// Offer nothing when unset, and every card for "all".
	value = strings.TrimSpace(value)
	switch value {
	case "":
		return nil, nil
	case forgeWorkerAllCards:
		return &forgeWorkerCards{all: true}, nil
	}

	// Otherwise list each PCI address once.
	var ids []string
	for id := range strings.SplitSeq(value, ",") {
		id = strings.TrimSpace(id)
		if id == "" || strings.ContainsAny(id, " \t\r\n") {
			return nil, errors.Errorf("parameter %q must be %q or PCI addresses separated by commas", forgeWorkerCardsParameter, forgeWorkerAllCards)
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for i := 1; i < len(ids); i++ {
		if ids[i] == ids[i-1] {
			return nil, errors.Errorf("parameter %q lists card %q twice", forgeWorkerCardsParameter, ids[i])
		}
	}
	return &forgeWorkerCards{ids: ids}, nil
}

// choose returns the detected cards the selection offers, or an error
// identifying each listed card the host does not have.
func (c *forgeWorkerCards) choose(detected []*s4wave_device.GraphicsCard) ([]*s4wave_device.GraphicsCard, error) {
	// Offer every detected card for "all".
	if c.all {
		return detected, nil
	}

	// Index the host's cards, then take each listed one.
	byID := make(map[string]*s4wave_device.GraphicsCard, len(detected))
	for _, card := range detected {
		byID[card.GetId()] = card
	}
	var chosen []*s4wave_device.GraphicsCard
	var missing []string
	for _, id := range c.ids {
		card, ok := byID[id]
		if !ok {
			missing = append(missing, id)
			continue
		}
		chosen = append(chosen, card)
	}
	if len(missing) != 0 {
		return nil, errors.Errorf("parameter %q names cards this host does not have: %s", forgeWorkerCardsParameter, strings.Join(missing, ", "))
	}
	return chosen, nil
}

// verifyForgeWorkerLink proves the declared Worker object exists, carries the
// forge/worker type quad, and belongs to a Cluster that can assign it work.
func verifyForgeWorkerLink(ctx context.Context, ws world.WorldState, workerObjectKey string) error {
	// Check the worker type and require it to belong to a Cluster.
	{
		_, objectState, err := forge_worker.LookupWorker(ctx, ws, workerObjectKey)
		world.ReleaseObjectState(objectState)
		if err != nil {
			return errors.Wrapf(err, "verify forge worker %q", workerObjectKey)
		}
	}
	if err := forge_worker.CheckWorkerType(ctx, ws, workerObjectKey); err != nil {
		return errors.Wrapf(err, "verify forge worker %q", workerObjectKey)
	}
	clusterKeys, err := forge_cluster.ListWorkerClusters(ctx, ws, workerObjectKey)
	if err != nil {
		return errors.Wrapf(err, "list clusters for Forge Worker %q", workerObjectKey)
	}
	if len(clusterKeys) == 0 {
		return errors.Errorf("Forge Worker %q is not assigned to a Cluster", workerObjectKey)
	}
	for _, clusterKey := range clusterKeys {
		if err := forge_cluster.CheckClusterType(ctx, ws, clusterKey); err != nil {
			return errors.Wrapf(err, "verify Cluster %q for Forge Worker %q", clusterKey, workerObjectKey)
		}
	}
	return nil
}

// verifyForgeWorkerPeer proves the Worker's keypairs include devicePeerID, the
// peer the plugin signs for. A Worker linked to other peers cannot take work
// from its Cluster on this Device.
func verifyForgeWorkerPeer(ctx context.Context, ws world.WorldState, workerObjectKey, devicePeerID string) error {
	// Read the keypairs the Worker acts as.
	keypairs, _, err := forge_worker.CollectWorkerKeypairs(ctx, ws, workerObjectKey)
	if err != nil {
		return errors.Wrapf(err, "collect keypairs for Forge Worker %q", workerObjectKey)
	}

	// Match one keypair against the Device's peer, keeping the others to report.
	var workerPeerIDs []string
	for _, keypair := range keypairs {
		peerID, err := keypair.ParsePeerID()
		if err != nil {
			continue
		}
		if peerID.String() == devicePeerID {
			return nil
		}
		workerPeerIDs = append(workerPeerIDs, peerID.String())
	}
	if len(workerPeerIDs) == 0 {
		return errors.Errorf("Forge Worker %q has no usable keypair", workerObjectKey)
	}
	return errors.Errorf("Forge Worker %q peers %q do not include Device peer %q", workerObjectKey, workerPeerIDs, devicePeerID)
}

// _ is a type assertion
var _ s4wave_flowgraph.FlowgraphNodeType = forgeWorker{}

// _ is a type assertion
var _ s4wave_flowgraph.FlowgraphNodeCapability = forgeWorker{}
