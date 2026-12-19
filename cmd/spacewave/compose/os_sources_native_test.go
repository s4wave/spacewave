//go:build !js

package spacewave_compose_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	spacewave_compose "github.com/s4wave/spacewave/cmd/spacewave/compose"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
)

// TestOSSourcesNativeConfigValidation verifies that LoadNativeOSSourcesConfig
// fails closed for unset env, host "/", "$HOME", symlinks to "/", and
// directories missing .spacewave-toolroot, and accepts a guarded dedicated dir.
func TestOSSourcesNativeConfigValidation(t *testing.T) {
	// Unset toolroot env fails closed with ErrToolRootRequired.
	t.Setenv(spacewave_compose.EnvOSSourcesToolRoot, "")
	t.Setenv(spacewave_compose.EnvOSSourcesToolRootBaseDirs, "")
	if _, err := spacewave_compose.LoadNativeOSSourcesConfig(); !errors.Is(err, os_sources_service.ErrToolRootRequired) {
		t.Fatalf("expected ErrToolRootRequired when env unset, got %v", err)
	}

	// Host "/" and user home directory are rejected fail-closed.
	t.Setenv(spacewave_compose.EnvOSSourcesToolRoot, "/")
	if _, err := spacewave_compose.LoadNativeOSSourcesConfig(); !errors.Is(err, os_sources.ErrHostRootForbidden) {
		t.Fatalf("expected ErrHostRootForbidden for host /, got %v", err)
	}
	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		t.Setenv(spacewave_compose.EnvOSSourcesToolRoot, home)
		if _, err := spacewave_compose.LoadNativeOSSourcesConfig(); !errors.Is(err, os_sources.ErrHostRootForbidden) {
			t.Fatalf("expected ErrHostRootForbidden for $HOME, got %v", err)
		}
	}

	// Directory missing .spacewave-toolroot marker and symlink to "/" are rejected.
	baseDir := t.TempDir()
	unmarked := filepath.Join(baseDir, "unmarked")
	if err := os.MkdirAll(unmarked, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(spacewave_compose.EnvOSSourcesToolRootBaseDirs, baseDir)
	t.Setenv(spacewave_compose.EnvOSSourcesToolRoot, unmarked)
	if _, err := spacewave_compose.LoadNativeOSSourcesConfig(); !errors.Is(err, os_sources.ErrHostRootForbidden) {
		t.Fatalf("expected ErrHostRootForbidden for unmarked toolroot, got %v", err)
	}
	escapeLink := filepath.Join(baseDir, "escape")
	if err := os.Symlink("/", escapeLink); err != nil {
		t.Fatal(err)
	}
	t.Setenv(spacewave_compose.EnvOSSourcesToolRoot, escapeLink)
	if _, err := spacewave_compose.LoadNativeOSSourcesConfig(); !errors.Is(err, os_sources.ErrHostRootForbidden) {
		t.Fatalf("expected ErrHostRootForbidden for symlink to /, got %v", err)
	}

	// Dedicated directory with .spacewave-toolroot marker succeeds with resolved HostRoot.
	validRoot := filepath.Join(baseDir, "valid-toolroot")
	if err := os.MkdirAll(validRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os_sources.WriteToolRootMarker(validRoot); err != nil {
		t.Fatal(err)
	}
	t.Setenv(spacewave_compose.EnvOSSourcesToolRoot, validRoot)
	cfg, err := spacewave_compose.LoadNativeOSSourcesConfig()
	if err != nil {
		t.Fatalf("expected valid guarded toolroot, got %v", err)
	}
	if cfg.ToolRoot.GetHost() == nil || cfg.ToolRoot.GetHost().GetHostPath() == "" || cfg.ToolRootGuard == nil {
		t.Fatalf("expected resolved HostRoot and guard, got %+v", cfg)
	}
}

// TestOSSourcesSpaceRegistrarFailClosedGuards checks that
// NewSpaceServiceRegistrar refuses unsandboxed registration without runtime and
// consent, and that NewOSSourcesSpaceRegistrarWithConfig constructs safely
// while dropping invalid host "/" ToolRoots.
func TestOSSourcesSpaceRegistrarFailClosedGuards(t *testing.T) {
	// Refuse registration lacking both runtime/consent and test ProvisionerFactory.
	badReg := os_sources_service.NewSpaceServiceRegistrar(os_sources_service.SpaceRegistrarConfig{})
	if err := badReg(nil, nil); err == nil {
		t.Fatal("expected NewSpaceServiceRegistrar to fail closed without runtime and consent")
	}

	// Verify NewOSSourcesSpaceRegistrarWithConfig handles nil SpaceResource cleanly
	// even when supplied an invalid host "/" ToolRoot (which is dropped fail-closed).
	store, err := device_policy.NewPolicyStore(filepath.Join(t.TempDir(), "device-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	reg := spacewave_compose.NewOSSourcesSpaceRegistrarWithConfig(
		store,
		spacewave_compose.NativeOSSourcesConfig{
			ToolRoot: &forge_sandbox.SandboxRoot{
				Source: &forge_sandbox.SandboxRoot_Host{
					Host: &forge_sandbox.HostRoot{HostPath: "/"},
				},
			},
		},
	)
	if err := reg(nil, nil); err != nil {
		t.Fatalf("expected nil SpaceResource to be skipped cleanly, got %v", err)
	}
	envReg := spacewave_compose.NewOSSourcesSpaceRegistrar(store)
	if err := envReg(nil, nil); err != nil {
		t.Fatalf("expected env registrar to skip nil SpaceResource cleanly, got %v", err)
	}
}
