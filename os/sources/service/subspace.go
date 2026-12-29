package os_sources_service

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	os_space "github.com/s4wave/spacewave/os/space"
	os_space_subspace "github.com/s4wave/spacewave/os/space/subspace"
	"github.com/sirupsen/logrus"
)

const (
	// defaultClusterKey names the Forge Cluster created inside each disposable staging sub-Space.
	defaultClusterKey = "forge/cluster/os-sources"
	// defaultWorkerMilliCPU is the fallback Worker CPU envelope when Device leaves it zero.
	defaultWorkerMilliCPU = 2000
	// defaultWorkerMemoryBytes is the fallback Worker memory envelope (4 GiB).
	defaultWorkerMemoryBytes = 4 << 30
)

// SpacewaveSubSpaceProvisioner creates and mounts real Spacewave disposable
// sub-Spaces via os/space/subspace, attaching a real Bubblewrap Forge Cluster
// and Worker inside each child Space.
type SpacewaveSubSpaceProvisioner struct {
	// le records child sub-Space lifecycle events.
	le *logrus.Entry
	// b is the ControllerBus hosting providers and Space mounts.
	b bus.Bus
	// parentEngineID identifies the parent Space's provider, account, and ID.
	parentEngineID string
	// runtime executes Bubblewrap-isolated Forge Sandbox Tasks on this host.
	runtime forge_sandbox.SandboxRuntime
	// consent enforces local DevicePolicy consent for Bubblewrap execution.
	consent forge_sandbox.PolicyConsent
	// renewInterval overrides the child Worker lease renewal interval when positive.
	renewInterval time.Duration
}

// NewSpacewaveSubSpaceProvisioner constructs a production SubSpaceProvisioner
// backed by real Spacewave ProviderAccount and space.ExMountSpaceSoBody APIs.
func NewSpacewaveSubSpaceProvisioner(
	le *logrus.Entry,
	b bus.Bus,
	parentEngineID string,
	runtime forge_sandbox.SandboxRuntime,
	consent forge_sandbox.PolicyConsent,
) *SpacewaveSubSpaceProvisioner {
	if le == nil {
		le = logrus.NewEntry(logrus.New())
	}
	return &SpacewaveSubSpaceProvisioner{
		le:             le,
		b:              b,
		parentEngineID: strings.TrimSpace(parentEngineID),
		runtime:        runtime,
		consent:        consent,
	}
}

// SetRenewInterval overrides the periodic Worker lease renewal interval for
// child Spaces created by p. A non-positive duration uses the default.
func (p *SpacewaveSubSpaceProvisioner) SetRenewInterval(interval time.Duration) {
	p.renewInterval = interval
}

// CreateSourceSpace creates a fresh disposable Space via os/space/subspace and
// boots a real Bubblewrap Forge Cluster and Worker inside it on a dedicated bus.
func (p *SpacewaveSubSpaceProvisioner) CreateSourceSpace(
	ctx context.Context,
	req CreateSourceSpaceRequest,
) (*IsolatedSourceSpace, error) {
	// Create and mount the disposable child Space under the parent's account.
	if p == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "controller bus is required")
	}
	spaceName := os_space_subspace.FormatChildSpaceName("os-sources", req.HandoffID, "os-sources-stage")
	mounted, err := os_space_subspace.CreateChildSpace(ctx, p.b, p.parentEngineID, spaceName, req.LifecycleCtx)
	if err != nil {
		return nil, mapSourcesSubSpaceError(err)
	}

	// Boot the Bubblewrap Forge Cluster and Worker inside the child Space.
	clusterKey := strings.TrimSpace(req.ClusterKey)
	if clusterKey == "" {
		clusterKey = defaultClusterKey
	}
	sender := req.Sender
	if sender == "" {
		sender = mounted.DefaultSender
	}
	worker, err := os_space_subspace.StartLocalSandboxWorker(mounted.RunCtx, p.le, p.b, os_space_subspace.WorkerConfig{
		Role:               "os-sources",
		ChildEngine:        mounted.Engine,
		ChildEngineID:      mounted.EngineID,
		ChildWS:            mounted.WorldState,
		ClusterKey:         clusterKey,
		Device:             req.Device,
		Sender:             sender,
		Runtime:            p.runtime,
		Consent:            p.consent,
		DefaultMilliCPU:    defaultWorkerMilliCPU,
		DefaultMemoryBytes: defaultWorkerMemoryBytes,
		RenewInterval:      p.renewInterval,
	})
	if err != nil {
		mounted.Release()
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "bootstrap child space forge worker: %v", err)
	}

	// Return an idempotent cleanup closure releasing worker controllers and Space mount.
	var once sync.Once
	release := func() {
		once.Do(func() {
			worker.Stop()
			mounted.Release()
		})
	}
	return &IsolatedSourceSpace{
		ChildSpaceID: mounted.ChildSpaceID,
		EngineID:     mounted.EngineID,
		Engine:       mounted.Engine,
		WorldState:   mounted.WorldState,
		ClusterKey:   clusterKey,
		WorkerPeerID: worker.WorkerPeerID,
		Sender:       sender,
		Release:      release,
	}, nil
}

// OpenSourceSpace mounts an existing disposable child Space by SharedObject ID
// for crash-safe WatchHandoff, InspectHandoff, or PromoteHandoff readback.
func (p *SpacewaveSubSpaceProvisioner) OpenSourceSpace(
	ctx context.Context,
	childSpaceID string,
) (world.WorldState, func(), error) {
	if p == nil {
		return nil, nil, errors.Wrap(ErrSubSpaceUnavailable, "controller bus is required")
	}
	opened, err := os_space_subspace.OpenChildSpace(ctx, p.b, p.parentEngineID, childSpaceID)
	if err != nil {
		return nil, nil, mapSourcesSubSpaceError(err)
	}
	return opened.WorldState, opened.Release, nil
}

// StartLocalSandboxWorker attaches Forge World ops, a Cluster, a Worker, and a
// Bubblewrap-isolated forge/lib/sandbox controller stack to childEngine on a
// dedicated per-handoff ControllerBus. It fails closed when runtime is nil.
func StartLocalSandboxWorker(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	childEngine world.Engine,
	childEngineID string,
	childWS world.WorldState,
	clusterKey string,
	device *os_space.ApprovedDevice,
	sender peer.ID,
	runtime forge_sandbox.SandboxRuntime,
	consent forge_sandbox.PolicyConsent,
) (string, func(), error) {
	worker, err := os_space_subspace.StartLocalSandboxWorker(ctx, le, b, os_space_subspace.WorkerConfig{
		Role:               "os-sources",
		ChildEngine:        childEngine,
		ChildEngineID:      childEngineID,
		ChildWS:            childWS,
		ClusterKey:         clusterKey,
		Device:             device,
		Sender:             sender,
		Runtime:            runtime,
		Consent:            consent,
		DefaultMilliCPU:    defaultWorkerMilliCPU,
		DefaultMemoryBytes: defaultWorkerMemoryBytes,
	})
	if err != nil {
		return "", nil, mapSourcesSubSpaceError(err)
	}
	return worker.WorkerPeerID, worker.Stop, nil
}

// mapSourcesSubSpaceError translates os/space/subspace sentinel errors into
// os/sources/service sentinel errors so callers preserve their error contracts.
func mapSourcesSubSpaceError(err error) error {
	switch {
	case errors.Is(err, os_space_subspace.ErrAccessDenied):
		return errors.Wrap(ErrAccessDenied, err.Error())
	case errors.Is(err, os_space_subspace.ErrDeviceNotApproved):
		return errors.Wrap(ErrDeviceNotApproved, err.Error())
	case errors.Is(err, os_space_subspace.ErrNotFound):
		return errors.Wrap(ErrHandoffNotFound, err.Error())
	case errors.Is(err, os_space_subspace.ErrUnavailable):
		return errors.Wrap(ErrSubSpaceUnavailable, err.Error())
	default:
		return err
	}
}

// _ is a type assertion.
var _ SubSpaceProvisioner = (*SpacewaveSubSpaceProvisioner)(nil)
