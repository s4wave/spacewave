package os_space_subspace

import (
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	os_space "github.com/s4wave/spacewave/os/space"
)

// WorkerConfig parameterizes a local Bubblewrap Forge Worker attached to one
// disposable child Space.
type WorkerConfig struct {
	// Role names the owning OS service ("os-build" or "os-sources") for object
	// labels and claim identifiers.
	Role string
	// ChildEngine is the disposable child Space's WorldEngine.
	ChildEngine world.Engine
	// ChildEngineID is the disposable child Space's WorldEngine identifier.
	ChildEngineID string
	// ChildWS wraps ChildEngine for seeding the Cluster and Worker objects.
	ChildWS world.WorldState
	// ClusterKey is the Forge Cluster World object key inside the child Space.
	ClusterKey string
	// Device supplies the approved Device identity, Worker key, and capacity bounds.
	Device *os_space.ApprovedDevice
	// Sender is the World writer peer ID, defaulting to the ephemeral Worker peer.
	Sender peer.ID
	// Runtime executes Bubblewrap-isolated Forge Sandbox Tasks on this host.
	Runtime forge_sandbox.SandboxRuntime
	// Consent enforces local DevicePolicy consent for Bubblewrap execution.
	Consent forge_sandbox.PolicyConsent
	// DefaultMilliCPU is the fallback Worker CPU envelope when Device leaves it zero.
	DefaultMilliCPU uint64
	// DefaultMemoryBytes is the fallback Worker memory envelope when Device leaves it zero.
	DefaultMemoryBytes uint64
	// RenewInterval overrides WorkerAdmission's lease renewal interval when positive.
	RenewInterval time.Duration
}
