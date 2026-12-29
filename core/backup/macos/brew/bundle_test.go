package backup_macos_brew

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_macos_mock "github.com/s4wave/spacewave/core/backup/macos/mock"
	"gotest.tools/v3/assert"
)

// TestBundleCaptureDescribeAndFallbacks verifies Homebrew 7+ --describe and sub-dumper fallbacks.
func TestBundleCaptureDescribeAndFallbacks(t *testing.T) {
	// Configure a mock runner where --describe is disabled and go env GOBIN fails.
	runner := backup_macos_mock.NewCommandRunner("brew")
	runner.OnCommand("brew bundle dump --describe --file=-", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{
			ExitCode: 1,
			Stderr:   []byte("Error: Calling the `--describe` switch is disabled. Use the default behaviour instead.\n"),
		}, errors.New("exit status 1")
	})
	runner.OnCommand("brew bundle dump --file=-", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{
			ExitCode: 1,
			Stderr:   []byte("Error: Failure while executing; `/usr/bin/env go env GOBIN` exited with 127.\n"),
		}, errors.New("exit status 1")
	})
	runner.OnCommand("brew bundle dump --no-go --file=-", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{
			Stdout: []byte("# Version control\nbrew \"git\"\ncask \"ghostty\"\n"),
		}, nil
	})

	// Capture the Brewfile and confirm fallbacks produce a valid parsed document and warning.
	bb, err := NewBundle(runner)
	assert.NilError(t, err)
	res, err := bb.Capture(t.Context(), CaptureOptions{})
	assert.NilError(t, err)
	assert.Assert(t, res.Document != nil)
	assert.Equal(t, len(res.Document.Entries), 2)
	assert.Equal(t, len(res.Warnings), 1)
	assert.Equal(t, res.Warnings[0].Code, backup_macos.WarningCodeBrewDumpFallback)
	assert.Equal(t, res.Warnings[0].Item, "go")
}

// TestBundleCaptureMissingBrew verifies graceful warning when Homebrew is absent.
func TestBundleCaptureMissingBrew(t *testing.T) {
	// Verify default capture warns instead of failing when brew is absent.
	runner := backup_macos_mock.NewCommandRunner()
	bb, err := NewBundle(runner)
	assert.NilError(t, err)

	res, err := bb.Capture(t.Context(), CaptureOptions{})
	assert.NilError(t, err)
	assert.Equal(t, len(res.Warnings), 1)
	assert.Equal(t, res.Warnings[0].Code, backup_macos.WarningCodeBrewMissing)

	// Verify RequireBrew enforces an error when brew is missing.
	_, err = bb.Capture(t.Context(), CaptureOptions{RequireBrew: true})
	assert.Assert(t, err != nil)
}

// TestBundleRestoreWarningsAndMasUnsignedIn verifies per-item warnings for deprecated packages and unsigned-in MAS apps.
func TestBundleRestoreWarningsAndMasUnsignedIn(t *testing.T) {
	// Prepare a Brewfile with portable Homebrew entries and two Mac App Store entries.
	raw := strings.Join([]string{
		`brew "git"`,
		`brew "old-formula"`,
		`cask "retired-cask"`,
		`mas "Xcode", id: 497799835`,
		`mas "Tailscale", id: 1475387142`,
	}, "\n") + "\n"

	// Mock mas account as signed out and brew bundle install returning deprecated, disabled, and failure lines.
	runner := backup_macos_mock.NewCommandRunner("brew", "mas")
	runner.OnCommand("mas account", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{
			ExitCode: 1,
			Stderr:   []byte("Not signed in\n"),
		}, errors.New("exit status 1")
	})
	var receivedStdin string
	runner.OnCommand("brew bundle install --no-upgrade --file=-", func(_ context.Context, req backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		receivedStdin = string(req.Stdin)
		return backup_macos.CommandResult{
			ExitCode: 1,
			Stdout:   []byte("Installing old-formula has failed!\n"),
			Stderr: []byte(strings.Join([]string{
				`Warning: Formula old-formula has been deprecated because it is unmaintained!`,
				`Error: Cask retired-cask has been disabled because it is discontinued!`,
			}, "\n") + "\n"),
		}, errors.New("exit status 1")
	})

	// Run Restore and verify unsigned-in MAS apps are filtered and all per-item warnings are reported.
	bb, err := NewBundle(runner)
	assert.NilError(t, err)
	res, err := bb.Restore(t.Context(), raw, RestoreOptions{})
	assert.NilError(t, err)
	assert.Equal(t, res.PlannedCount, 3)
	assert.Equal(t, res.SkippedCount, 2)
	assert.Equal(t, res.ExitCode, 1)
	assert.Assert(t, !strings.Contains(receivedStdin, `mas "Xcode"`))
	assert.Assert(t, strings.Contains(receivedStdin, `brew "git"`))

	// Check every expected warning code and item name.
	codesByItem := make(map[string][]backup_macos.WarningCode)
	for _, w := range res.Warnings {
		codesByItem[w.Item] = append(codesByItem[w.Item], w.Code)
	}
	assert.DeepEqual(t, codesByItem["Xcode"], []backup_macos.WarningCode{backup_macos.WarningCodeMasNotSignedIn})
	assert.DeepEqual(t, codesByItem["Tailscale"], []backup_macos.WarningCode{backup_macos.WarningCodeMasNotSignedIn})
	assert.DeepEqual(t, codesByItem["retired-cask"], []backup_macos.WarningCode{backup_macos.WarningCodeBrewDisabled})
	assert.Assert(t, len(codesByItem["old-formula"]) == 2)
}

// TestBundleRestoreDryRun verifies dry-run validates syntax and checks mas without running brew bundle install.
func TestBundleRestoreDryRun(t *testing.T) {
	// Run dry-run restore when brew is present and mas is absent.
	raw := "brew \"git\"\nmas \"Xcode\", id: 497799835\n"
	runner := backup_macos_mock.NewCommandRunner("brew")
	bb, err := NewBundle(runner)
	assert.NilError(t, err)

	res, err := bb.Restore(t.Context(), raw, RestoreOptions{DryRun: true})
	assert.NilError(t, err)
	assert.Equal(t, res.DryRun, true)
	assert.Equal(t, res.PlannedCount, 1)
	assert.Equal(t, res.SkippedCount, 1)
	assert.Equal(t, runner.CountByName("brew"), 0)
	assert.Equal(t, len(res.Warnings), 1)
	assert.Equal(t, res.Warnings[0].Code, backup_macos.WarningCodeMasMissing)

	// Confirm malformed Brewfile fails dry-run parse immediately.
	_, err = bb.Restore(t.Context(), "invalid_directive \"bad\"\n", RestoreOptions{DryRun: true})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrInvalidBrewfile))
}
