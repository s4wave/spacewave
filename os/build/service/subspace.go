package os_build_service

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
	os_build "github.com/s4wave/spacewave/os/build"
	os_space "github.com/s4wave/spacewave/os/space"
	os_space_subspace "github.com/s4wave/spacewave/os/space/subspace"
	"github.com/sirupsen/logrus"
)

const (
	// defaultClusterKey names the Forge Cluster created inside each isolated run sub-Space.
	defaultClusterKey = "forge/cluster/os-build"
	// defaultWorkerMilliCPU is the fallback Worker CPU envelope when Device leaves it zero.
	defaultWorkerMilliCPU = 4000
	// defaultWorkerMemoryBytes is the fallback Worker memory envelope (16 GiB).
	defaultWorkerMemoryBytes = 16 << 30
)

// SpacewaveSubSpaceProvisioner creates and mounts real Spacewave sub-Spaces
// using os/space/subspace and wraps each child Space in os_build.ChildSpace.
type SpacewaveSubSpaceProvisioner struct {
	// le records sub-Space lifecycle events.
	le *logrus.Entry
	// b is the ControllerBus hosting providers, Spaces, and Forge controllers.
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

// CreateRunSpace creates a new isolated Space via os/space/subspace, wraps it
// in os_build.ChildSpace, and attaches a real Bubblewrap Forge Worker inside it.
func (p *SpacewaveSubSpaceProvisioner) CreateRunSpace(
	ctx context.Context,
	req CreateRunSpaceRequest,
) (*IsolatedRunSpace, error) {
	// Create and mount the disposable child Space under the parent's account.
	if p == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "controller bus is required")
	}
	spaceName := os_space_subspace.FormatChildSpaceName("os-build", req.RunID, "os-build-run")
	mounted, err := os_space_subspace.CreateChildSpace(ctx, p.b, p.parentEngineID, spaceName, req.LifecycleCtx)
	if err != nil {
		return nil, mapBuildSubSpaceError(err)
	}

	// Wrap the child WorldEngine in its fail-closed ChildSpacePolicy boundary.
	clusterKey := strings.TrimSpace(req.ClusterKey)
	if clusterKey == "" {
		clusterKey = defaultClusterKey
	}
	sender := req.Sender
	if sender == "" {
		sender = mounted.DefaultSender
	}
	policy := buildRunChildPolicy(mounted.ChildSpaceID, req.ParentSpaceID, req.ReadInputs, req.PromoteTargets)
	child, err := os_build.NewChildSpace(policy, mounted.Engine, mounted.WorldState, sender)
	if err != nil {
		mounted.Release()
		return nil, err
	}

	// Start the real Forge Cluster, Worker, and Bubblewrap sandbox stack inside child.
	worker, err := os_space_subspace.StartLocalSandboxWorker(mounted.RunCtx, p.le, p.b, os_space_subspace.WorkerConfig{
		Role:               "os-build",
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

	// Compose an idempotent teardown closure releasing worker controllers and Space mount.
	var once sync.Once
	release := func() {
		once.Do(func() {
			worker.Stop()
			mounted.Release()
		})
	}
	return &IsolatedRunSpace{
		Child:        child,
		ChildSpaceID: mounted.ChildSpaceID,
		EngineID:     mounted.EngineID,
		ClusterKey:   clusterKey,
		WorkerPeerID: worker.WorkerPeerID,
		WorkerLostCh: worker.WorkerLostCh,
		Release:      release,
	}, nil
}

// OpenRunSpace mounts an existing disposable run sub-Space by its SharedObject
// ID for crash-safe WatchBuildRun reconnect or InspectArtifactTree readback.
func (p *SpacewaveSubSpaceProvisioner) OpenRunSpace(
	ctx context.Context,
	childSpaceID string,
) (*os_build.ChildSpace, func(), error) {
	// Mount the existing child Space while refusing any parent Space ID target.
	if p == nil {
		return nil, nil, errors.Wrap(ErrSubSpaceUnavailable, "controller bus is required")
	}
	opened, err := os_space_subspace.OpenChildSpace(ctx, p.b, p.parentEngineID, childSpaceID)
	if err != nil {
		return nil, nil, mapBuildSubSpaceError(err)
	}

	// Wrap the mounted WorldEngine in a read-only ChildSpace handle for reconnect.
	policy := &os_build.ChildSpacePolicy{
		ChildSpaceID:    opened.ChildSpaceID,
		ParentSpaceID:   opened.ParentSpaceID,
		AllowedBackends: map[string]struct{}{forge_sandbox.BackendBwrap: {}},
	}
	child, err := os_build.NewChildSpace(policy, opened.Engine, opened.WorldState, "")
	if err != nil {
		opened.Release()
		return nil, nil, err
	}
	return child, opened.Release, nil
}

// StartLocalSandboxWorker attaches Forge World ops, a Cluster, a Worker, and a
// Bubblewrap-isolated forge/lib/sandbox controller stack to childEngine.
// It fails closed when runtime is nil (never falls back to host execution).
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
) (string, func(), <-chan struct{}, error) {
	worker, err := os_space_subspace.StartLocalSandboxWorker(ctx, le, b, os_space_subspace.WorkerConfig{
		Role:               "os-build",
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
		return "", nil, nil, mapBuildSubSpaceError(err)
	}
	return worker.WorkerPeerID, worker.Stop, worker.WorkerLostCh, nil
}

// mapBuildSubSpaceError translates os/space/subspace sentinel errors into
// os/build/service sentinel errors so callers preserve their error contracts.
func mapBuildSubSpaceError(err error) error {
	switch {
	case errors.Is(err, os_space_subspace.ErrAccessDenied):
		return errors.Wrap(ErrAccessDenied, err.Error())
	case errors.Is(err, os_space_subspace.ErrDeviceNotApproved):
		return errors.Wrap(ErrDeviceNotApproved, err.Error())
	case errors.Is(err, os_space_subspace.ErrNotFound):
		return errors.Wrap(ErrRunNotFound, err.Error())
	case errors.Is(err, os_space_subspace.ErrUnavailable):
		return errors.Wrap(ErrSubSpaceUnavailable, err.Error())
	default:
		return err
	}
}

// buildRunChildPolicy builds the fail-closed ChildSpacePolicy for one build run.
func buildRunChildPolicy(
	childSpaceID string,
	parentSpaceID string,
	readInputs map[string]struct{},
	promoteTargets map[string]struct{},
) *os_build.ChildSpacePolicy {
	// Copy caller-supplied maps defensively so later mutations cannot alter policy.
	reads := make(map[string]struct{}, len(readInputs))
	for k := range readInputs {
		reads[k] = struct{}{}
	}
	promotes := make(map[string]struct{}, len(promoteTargets))
	for k := range promoteTargets {
		promotes[k] = struct{}{}
	}
	return &os_build.ChildSpacePolicy{
		ChildSpaceID:        childSpaceID,
		ParentSpaceID:       parentSpaceID,
		ReadInputs:          reads,
		WriteOutputPrefixes: []string{"forge/job/os-", "os/build/run/"},
		AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
		PromoteTargets:      promotes,
	}
}

// _ enforces interface compliance at compile time.
var _ SubSpaceProvisioner = (*SpacewaveSubSpaceProvisioner)(nil)
