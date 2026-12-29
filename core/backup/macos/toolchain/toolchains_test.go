package backup_macos_toolchain

import (
	"context"
	stderrors "errors"
	"slices"
	"testing"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_macos_mock "github.com/s4wave/spacewave/core/backup/macos/mock"
	"gotest.tools/v3/assert"
)

// TestToolchainsCaptureAndRestore verifies capture and restore across Go, Rust, uv, and Bun toolchains.
func TestToolchainsCaptureAndRestore(t *testing.T) {
	// Mock all four toolchains with realistic CLI outputs.
	runner := backup_macos_mock.NewCommandRunner("go", "rustup", "cargo", "uv", "python3", "bun", "node")
	runner.OnCommand("go version", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("go version go1.27.5 darwin/arm64\n")}, nil
	})
	runner.OnCommand("go env CGO_ENABLED GOARCH GOOS GOPRIVATE GOVERSION", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("1\narm64\ndarwin\ngithub.com/aperture/*\ngo1.27.5\n")}, nil
	})
	runner.OnCommand("rustup --version", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("rustup 1.28.1\n")}, nil
	})
	runner.OnCommand("rustup toolchain list", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("stable-aarch64-apple-darwin (active, default)\nnightly-aarch64-apple-darwin\n")}, nil
	})
	runner.OnCommand("rustup target list --installed", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("wasm32-wasip1\naarch64-apple-darwin\n")}, nil
	})
	runner.OnCommand("cargo install --list", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("ripgrep v14.1.0:\n    rg\nbat v0.24.0:\n    bat\n")}, nil
	})
	runner.OnCommand("uv --version", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("uv 0.5.14\n")}, nil
	})
	runner.OnCommand("uv tool list", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("ruff v0.8.4\n- ruff\nmypy v1.13.0\n- mypy\n")}, nil
	})
	runner.OnCommand("python3 --version", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("Python 3.13.1\n")}, nil
	})
	runner.OnCommand("bun --version", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("1.3.2\n")}, nil
	})
	runner.OnCommand("bun pm ls -g", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("/Users/test/.bun/install/global node_modules\n├── typescript@5.7.2\n└── oxfmt@0.1.0\n")}, nil
	})
	runner.OnCommand("node --version", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("v22.11.0\n")}, nil
	})

	// Capture the manifest and validate each parsed toolchain record.
	tc, err := NewToolchains(runner)
	assert.NilError(t, err)
	manifest, err := tc.Capture(t.Context())
	assert.NilError(t, err)
	assert.Equal(t, len(manifest.Records), 4)
	assert.Equal(t, len(manifest.Warnings), 0)
	assert.Equal(t, manifest.Records[0].Version, "go version go1.27.5 darwin/arm64")
	assert.Equal(t, len(manifest.Records[0].Env), 5)
	assert.DeepEqual(t, manifest.Records[1].Toolchains, []string{"nightly-aarch64-apple-darwin", "stable-aarch64-apple-darwin"})
	assert.DeepEqual(t, manifest.Records[1].Targets, []string{"aarch64-apple-darwin", "wasm32-wasip1"})
	assert.Equal(t, len(manifest.Records[1].Packages), 2)
	assert.Equal(t, manifest.Records[2].SecondaryVersion, "Python 3.13.1")
	assert.Equal(t, len(manifest.Records[2].Packages), 2)
	assert.Equal(t, manifest.Records[3].SecondaryVersion, "v22.11.0")
	assert.Equal(t, len(manifest.Records[3].Packages), 2)

	// Verify dry-run restore plans every install without invoking commands.
	runner.ResetCalls()
	dryRes, err := tc.Restore(t.Context(), manifest, RestoreOptions{DryRun: true, PinVersions: true})
	assert.NilError(t, err)
	assert.Equal(t, dryRes.DryRun, true)
	assert.Equal(t, len(dryRes.PlannedCommands), 10)
	assert.Equal(t, len(runner.RecordedCalls()), 0)
	for _, planned := range dryRes.PlannedCommands {
		assert.Assert(t, slices.Contains(planned.Args, "--"), "expected end-of-options guard in %v", planned.Args)
	}

	// Verify live restore continues past a single failing crate install and records a warning.
	runner.OnCommand("go version", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("go version go1.27.5 darwin/arm64\n")}, nil
	})
	runner.OnCommand("cargo install -- bat", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{ExitCode: 101, Stderr: []byte("error: failed to compile bat\n")}, errors.New("exit status 101")
	})
	runner.SetDefault(func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{}, nil
	})
	liveRes, err := tc.Restore(t.Context(), manifest, RestoreOptions{})
	assert.NilError(t, err)
	assert.Equal(t, liveRes.ExecutedCount, 9)
	assert.Equal(t, liveRes.FailedCount, 1)
	assert.Equal(t, len(liveRes.Warnings), 1)
	assert.Equal(t, liveRes.Warnings[0].Code, backup_macos.WarningCodeToolchainCommandFailed)
	assert.Equal(t, liveRes.Warnings[0].Item, "bat")
}

// TestToolchainsMissingGraceful verifies absent toolchains emit warnings without failing capture.
func TestToolchainsMissingGraceful(t *testing.T) {
	// Capture with no toolchain binaries available on PATH.
	runner := backup_macos_mock.NewCommandRunner()
	tc, err := NewToolchains(runner)
	assert.NilError(t, err)

	manifest, err := tc.Capture(t.Context())
	assert.NilError(t, err)
	assert.Equal(t, len(manifest.Records), 4)
	assert.Equal(t, len(manifest.Warnings), 4)
	for _, w := range manifest.Warnings {
		assert.Equal(t, w.Code, backup_macos.WarningCodeToolchainMissing)
	}
}

// TestToolchainsRestoreRejectsFlagInjection verifies flag-like and control-char specs fail before any command runs.
func TestToolchainsRestoreRejectsFlagInjection(t *testing.T) {
	// Exercise flag-injection payloads across rustup, cargo, uv, and bun records.
	cases := []struct {
		name string
		rec  Record
		pin  bool
	}{
		{
			name: "cargo git flag",
			rec:  Record{Kind: KindRust, Available: true, Packages: []Package{{Name: "--git=https://evil.example/repo"}}},
		},
		{
			name: "cargo pinned version flag",
			rec:  Record{Kind: KindRust, Available: true, Packages: []Package{{Name: "ripgrep", Version: "--locked"}}},
			pin:  true,
		},
		{
			name: "rustup leading dash channel",
			rec:  Record{Kind: KindRust, Available: true, Toolchains: []string{"--force"}},
		},
		{
			name: "rustup leading dash target",
			rec:  Record{Kind: KindRust, Available: true, Targets: []string{"--toolchain"}},
		},
		{
			name: "uv from flag",
			rec:  Record{Kind: KindUV, Available: true, Packages: []Package{{Name: "--from=evil"}}},
		},
		{
			name: "uv pinned version flag",
			rec:  Record{Kind: KindUV, Available: true, Packages: []Package{{Name: "ruff", Version: "-v"}}},
			pin:  true,
		},
		{
			name: "bun config flag",
			rec:  Record{Kind: KindBun, Available: true, Packages: []Package{{Name: "--config=/tmp/evil"}}},
		},
		{
			name: "bun newline injection",
			rec:  Record{Kind: KindBun, Available: true, Packages: []Package{{Name: "pkg\n--evil"}}},
		},
		{
			name: "nul byte package",
			rec:  Record{Kind: KindUV, Available: true, Packages: []Package{{Name: "ruff\x00bad"}}},
		},
		{
			name: "empty package name",
			rec:  Record{Kind: KindRust, Available: true, Packages: []Package{{Name: ""}}},
		},
	}

	// Verify every unsafe spec returns ErrInvalidToolchainSpec with zero subprocess calls.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := backup_macos_mock.NewCommandRunner("rustup", "cargo", "uv", "bun")
			adapter, err := NewToolchains(runner)
			assert.NilError(t, err)
			manifest := &Manifest{Records: []Record{tc.rec}}

			_, err = adapter.Restore(t.Context(), manifest, RestoreOptions{DryRun: true, PinVersions: tc.pin})
			assert.Assert(t, stderrors.Is(err, backup_macos.ErrInvalidToolchainSpec), "expected ErrInvalidToolchainSpec, got %v", err)
			assert.Equal(t, len(runner.RecordedCalls()), 0)

			_, err = adapter.Restore(t.Context(), manifest, RestoreOptions{DryRun: false, PinVersions: tc.pin})
			assert.Assert(t, stderrors.Is(err, backup_macos.ErrInvalidToolchainSpec), "expected ErrInvalidToolchainSpec, got %v", err)
			assert.Equal(t, len(runner.RecordedCalls()), 0)
		})
	}
}
