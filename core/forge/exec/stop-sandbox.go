//go:build !js && !tinygo

package space_exec

import (
	"context"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// stopConfirmed stops runtimeID within sandboxBuildStopTimeout, even after ctx
// ends, and fails unless the runtime confirms that nothing of it runs. Untrusted
// code that still runs could change the output the Worker reads next.
func stopConfirmed(ctx context.Context, rt forge_sandbox.SandboxRuntime, runtimeID string) error {
	// Ask the runtime to stop.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandboxBuildStopTimeout)
	defer cancel()
	receipt, err := rt.Stop(stopCtx, runtimeID)
	if err != nil {
		return err
	}

	// Require its confirmation.
	if !receipt.GetRuntimeStopped() {
		return errors.New("the runtime did not confirm the stop")
	}
	return nil
}
