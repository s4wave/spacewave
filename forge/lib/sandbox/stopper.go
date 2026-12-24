package forge_lib_sandbox

import (
	"context"

	"github.com/pkg/errors"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// Stopper implements forge_runtime.RuntimeStopper by delegating to the
// matching SandboxRuntime adapter in Registry and returning its confirmed
// CleanupReceipt.RuntimeStopped status.
type Stopper struct {
	// registry maps backend IDs to live SandboxRuntime adapters.
	registry *forge_sandbox.Registry
	// fallback optionally handles backends outside registry (such as docker).
	fallback forge_runtime.RuntimeStopper
}

// NewStopper constructs a RuntimeStopper backed by registry with an optional
// fallback stopper for non-sandbox backends.
func NewStopper(registry *forge_sandbox.Registry, fallback forge_runtime.RuntimeStopper) *Stopper {
	return &Stopper{
		registry: registry,
		fallback: fallback,
	}
}

// StopRuntime stops the reservation's backend runtime and reports true only when
// CleanupReceipt confirms RuntimeStopped.
func (s *Stopper) StopRuntime(ctx context.Context, res *forge_runtime.Reservation) (bool, error) {
	// Dispatch to a registered SandboxRuntime adapter when present.
	rt := res.GetRuntime()
	if rt == nil {
		return true, nil
	}
	if s.registry != nil {
		if adapter, ok := s.registry.Get(rt.GetBackend()); ok {
			receipt, err := adapter.Stop(ctx, rt.GetId())
			if err != nil {
				return false, err
			}
			return receipt.GetRuntimeStopped(), nil
		}
	}

	// Delegate other backends (such as docker) to the fallback stopper.
	if s.fallback != nil {
		return s.fallback.StopRuntime(ctx, res)
	}
	return false, errors.Wrapf(forge_runtime.ErrStopDenied, "unsupported sandbox runtime backend %q", rt.GetBackend())
}

// _ is a type assertion
var _ forge_runtime.RuntimeStopper = (*Stopper)(nil)
