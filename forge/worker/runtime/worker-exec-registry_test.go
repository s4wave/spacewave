//go:build !tinygo && !js && !wasip1

package forge_worker_runtime

import (
	"testing"

	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_reconciler "github.com/s4wave/spacewave/sdk/sandbox/reconciler"
	"github.com/sirupsen/logrus"
)

// TestWorkerExecRegistryWiresSandboxPluginBuild verifies that native Workers
// wire BuildPluginConfigID with the Worker sandbox registry and mount resolver
// and respect SPACEWAVE_PLUGIN_BUILD_RELEASE overrides.
func TestWorkerExecRegistryWiresSandboxPluginBuild(t *testing.T) {
	// Check the default and overridden signed toolchain release keys.
	if got := pluginBuildReleaseKey(); got != defaultPluginBuildRelease {
		t.Fatalf("default pluginBuildReleaseKey() = %q, want %q", got, defaultPluginBuildRelease)
	}
	t.Setenv(envPluginBuildRelease, "os/bldr-custom")
	if got := pluginBuildReleaseKey(); got != "os/bldr-custom" {
		t.Fatalf("overridden pluginBuildReleaseKey() = %q, want os/bldr-custom", got)
	}

	// Verify newWorkerExecRegistry registers BuildPluginConfigID for both
	// sandboxed and fallback configurations without panicking.
	reg, err := forge_sandbox.NewRegistry(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mounts := sandbox_reconciler.NewMountResolver(logrus.NewEntry(logrus.New()), nil, "")
	execReg := newWorkerExecRegistry(nil, "space-1", reg, nil, mounts)
	if execReg.Lookup(space_exec.BuildPluginConfigID) == nil {
		t.Fatalf("expected %s handler in sandboxed worker exec registry", space_exec.BuildPluginConfigID)
	}
	fallbackReg := newWorkerExecRegistry(nil, "space-1", nil, nil, nil)
	if fallbackReg.Lookup(space_exec.BuildPluginConfigID) == nil {
		t.Fatalf("expected %s handler in fallback worker exec registry", space_exec.BuildPluginConfigID)
	}
}
