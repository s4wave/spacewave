package forge_sandbox

import (
	"context"
	stderrors "errors"
	"maps"
	"slices"

	"github.com/pkg/errors"
)

// Registry holds the SandboxRuntime backend adapters available on a host and
// selects one that satisfies a SandboxSpec without ever downgrading its
// isolation floor.
type Registry struct {
	// backends maps canonical backend IDs to their SandboxRuntime adapters.
	backends map[string]SandboxRuntime
}

// NewRegistry constructs a Registry containing the given SandboxRuntime
// adapters keyed by their advertised BackendId.
func NewRegistry(ctx context.Context, runtimes ...SandboxRuntime) (*Registry, error) {
	// Probe each adapter's capabilities and index it by canonical BackendId.
	r := &Registry{
		backends: make(map[string]SandboxRuntime, len(runtimes)),
	}
	for _, rt := range runtimes {
		if rt == nil {
			continue
		}
		caps, err := rt.Capabilities(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "probe sandbox backend capabilities")
		}
		id := caps.GetBackendId()
		if id == "" {
			return nil, errors.New("sandbox: backend advertised empty backend_id")
		}
		if _, exists := r.backends[id]; exists {
			return nil, errors.Errorf("sandbox: duplicate backend registration %q", id)
		}
		r.backends[id] = rt
	}
	return r, nil
}

// Get returns the registered SandboxRuntime for backendID.
func (r *Registry) Get(backendID string) (SandboxRuntime, bool) {
	if r == nil {
		return nil, false
	}
	rt, ok := r.backends[backendID]
	return rt, ok
}

// BackendIDs returns the sorted list of registered backend identifiers.
func (r *Registry) BackendIDs() []string {
	if r == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(r.backends))
}

// ReapOrphans has every backend stop the sandboxes whose daemon has died, and
// returns their names. Call it before starting any sandbox on this host.
func (r *Registry) ReapOrphans(ctx context.Context) ([]string, error) {
	var reaped []string
	var errs []error
	for _, id := range r.BackendIDs() {
		if reaper, ok := r.backends[id].(OrphanReaper); ok {
			names, err := reaper.ReapOrphans(ctx)
			reaped = append(reaped, names...)
			errs = append(errs, err)
		}
	}
	return reaped, stderrors.Join(errs...)
}

// StopAll has every backend stop the sandboxes this process still runs. Call it
// when the Worker exits, after its own owners have stopped them.
func (r *Registry) StopAll(ctx context.Context) error {
	var errs []error
	for _, id := range r.BackendIDs() {
		if stopper, ok := r.backends[id].(AllStopper); ok {
			errs = append(errs, stopper.StopAll(ctx))
		}
	}
	return stderrors.Join(errs...)
}

// Select chooses a registered SandboxRuntime that meets spec's isolation floor,
// network mode, capabilities, and local DevicePolicy consent. Selection fails
// closed with a typed error (such as ErrIsolationFloorUnmet or ErrPolicyDenied)
// and never silently downgrades isolation.
func (r *Registry) Select(
	ctx context.Context,
	spec *SandboxSpec,
	consent PolicyConsent,
	spaceID string,
) (SandboxRuntime, *BackendCapabilities, error) {
	// Validate the spec before probing backends.
	if err := spec.Validate(); err != nil {
		return nil, nil, err
	}
	if r == nil || len(r.backends) == 0 {
		return nil, nil, errors.Wrapf(ErrIsolationFloorUnmet, "no sandbox backends registered for %s", spec.GetIsolationFloor().String())
	}

	// Evaluate a pinned backend directly without falling back to any other.
	if pinned := spec.PinnedBackendID(); pinned != "" {
		rt, ok := r.backends[pinned]
		if !ok {
			return nil, nil, errors.Wrapf(ErrBackendNotFound, "pinned backend %q is not registered", pinned)
		}
		caps, err := rt.Capabilities(ctx)
		if err != nil {
			return nil, nil, err
		}
		if err := ValidateBackendCapabilities(spec, caps); err != nil {
			return nil, nil, err
		}
		if consent != nil {
			if err := consent.CheckConsent(ctx, spaceID, pinned, spec); err != nil {
				return nil, nil, err
			}
		}
		if err := checkHost(ctx, rt, spec); err != nil {
			return nil, nil, err
		}
		return rt, caps, nil
	}

	// Scan registered backends in deterministic order, picking the lowest
	// isolation floor that still meets or exceeds spec.IsolationFloor.
	var (
		chosenRT   SandboxRuntime
		chosenCaps *BackendCapabilities
		firstErr   error
	)
	for _, id := range r.BackendIDs() {
		rt := r.backends[id]
		caps, err := rt.Capabilities(ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := ValidateBackendCapabilities(spec, caps); err != nil {
			if firstErr == nil || errors.Is(err, ErrIsolationFloorUnmet) {
				firstErr = err
			}
			continue
		}
		if consent != nil {
			if err := consent.CheckConsent(ctx, spaceID, id, spec); err != nil {
				firstErr = err
				continue
			}
		}
		if err := checkHost(ctx, rt, spec); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if chosenCaps == nil || caps.GetIsolationFloor() < chosenCaps.GetIsolationFloor() {
			chosenRT = rt
			chosenCaps = caps
		}
	}
	if chosenRT != nil {
		return chosenRT, chosenCaps, nil
	}
	if firstErr != nil {
		return nil, nil, firstErr
	}
	return nil, nil, errors.Wrapf(ErrIsolationFloorUnmet, "no backend satisfies %s", spec.GetIsolationFloor().String())
}

// SupportsPluginBuild reports whether the registry holds at least one
// host-ready s4fs-ns or kvm-qemu runtime capable of both NETWORK_MODE_NONE and
// NETWORK_MODE_SPACE_ONLY. When declaredBackends is non-nil, the backend must
// also appear in declaredBackends.
func (r *Registry) SupportsPluginBuild(ctx context.Context, declaredBackends []string) bool {
	// Require at least one registered sandbox backend.
	if r == nil || len(r.backends) == 0 {
		return false
	}

	// Probe each eligible s4fs-ns or kvm-qemu backend for required isolation,
	// network modes, and host readiness.
	probeSpec := &SandboxSpec{
		Root: &SandboxRoot{
			Source: &SandboxRoot_Unixfs{
				Unixfs: &UnixfsRoot{ObjectKey: "toolchain/bldr"},
			},
		},
		IsolationFloor: IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		NetworkMode:    NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/usr/bin/bldr"},
		MilliCpu:       1,
		MemoryBytes:    1,
	}
	var declaredSet map[string]struct{}
	if declaredBackends != nil {
		declaredSet = make(map[string]struct{}, len(declaredBackends))
		for _, b := range declaredBackends {
			declaredSet[b] = struct{}{}
		}
	}
	for _, id := range r.BackendIDs() {
		if !IsPluginBuildSandboxBackend(id) {
			continue
		}
		if declaredSet != nil {
			if _, ok := declaredSet[id]; !ok {
				continue
			}
		}
		rt := r.backends[id]
		caps, err := rt.Capabilities(ctx)
		if err != nil {
			continue
		}
		if err := ValidateBackendCapabilities(probeSpec, caps); err != nil {
			continue
		}
		if !slices.Contains(caps.GetSupportedNetworkModes(), NetworkMode_NETWORK_MODE_SPACE_ONLY) {
			continue
		}
		if err := checkHost(ctx, rt, probeSpec); err != nil {
			continue
		}
		return true
	}
	return false
}

// checkHost runs rt's HostChecker when it implements one.
func checkHost(ctx context.Context, rt SandboxRuntime, spec *SandboxSpec) error {
	hc, ok := rt.(HostChecker)
	if !ok {
		return nil
	}
	return hc.CheckHost(ctx, spec)
}
