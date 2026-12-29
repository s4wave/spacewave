//go:build !js

package devtool

import (
	"slices"
	"testing"

	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
)

// TestBuildSandboxCommandRegistered verifies `bldr build-sandbox` is exposed on
// the DevtoolArgs subcommand tree with its canonical sandbox defaults.
func TestBuildSandboxCommandRegistered(t *testing.T) {
	// Inspect the registered subcommand list for build-sandbox.
	args := NewDevtoolArgs(nil)
	cmds := args.BuildSubCommands()
	found := false
	for _, cmd := range cmds {
		if cmd.Name == "build-sandbox" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("build-sandbox subcommand is not registered on DevtoolArgs")
	}

	// Check the canonical CLI argument vector built by bldr/sandbox.
	got := bldr_sandbox.BuildSandboxArgs("", "", "", "bldr.star", "sample-plugin", "js", "")
	want := []string{
		"build-sandbox",
		"--workspace", "/workspace",
		"--sdk", "/sdk",
		"--out", "/out",
		"--config", "bldr.star",
		"--manifest-id", "sample-plugin",
		"--platform-id", "js",
		"--build-type", "dev",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("BuildSandboxArgs = %v, want %v", got, want)
	}
}

// TestValidateSandboxBuildOptions verifies option defaults and fail-closed
// validation of paths, manifest IDs, platform IDs, and build types.
func TestValidateSandboxBuildOptions(t *testing.T) {
	// Accept canonical options and fill default mount directories.
	opts, err := validateSandboxBuildOptions(SandboxBuildOptions{
		ManifestID: "sample-plugin",
		PlatformID: "desktop/linux/amd64",
	})
	if err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
	if opts.WorkspaceDir != "/workspace" || opts.OutDir != "/out" || opts.ConfigPath != "bldr.yaml" {
		t.Fatalf("unexpected defaults: %+v", opts)
	}

	// Reject relative workspace, escaping config path, invalid platform, and bad manifest ID.
	cases := []SandboxBuildOptions{
		{WorkspaceDir: "rel", ManifestID: "sample-plugin", PlatformID: "js"},
		{OutDir: "rel", ManifestID: "sample-plugin", PlatformID: "js"},
		{ConfigPath: "../escape.yaml", ManifestID: "sample-plugin", PlatformID: "js"},
		{ManifestID: "../bad", PlatformID: "js"},
		{ManifestID: "sample-plugin", PlatformID: "bogus-platform"},
		{ManifestID: "sample-plugin", PlatformID: "js", BuildType: "unknown"},
	}
	for i, tc := range cases {
		if _, err := validateSandboxBuildOptions(tc); err == nil {
			t.Errorf("case %d (%+v): expected validation error, got nil", i, tc)
		}
	}
}
