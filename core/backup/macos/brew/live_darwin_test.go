//go:build darwin

package backup_macos_brew

import (
	"testing"

	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	"gotest.tools/v3/assert"
)

// TestLiveMacOSBrewfileDumpAndDryRunParse verifies live brew bundle dump and dry-run restore parse on macOS.
func TestLiveMacOSBrewfileDumpAndDryRunParse(t *testing.T) {
	// Skip cleanly only if Homebrew is not installed on the test machine.
	runner := backup_macos.NewExecCommandRunner()
	if _, err := runner.LookPath("brew"); err != nil {
		t.Skip("brew not installed")
	}

	// Capture a live Brewfile and verify dry-run parse and restore planning succeed.
	bb, err := NewBundle(runner)
	assert.NilError(t, err)
	capRes, err := bb.Capture(t.Context(), CaptureOptions{})
	assert.NilError(t, err)
	assert.Assert(t, capRes.Document != nil)
	assert.Assert(t, len(capRes.Document.Entries) > 0)

	dryRes, err := bb.Restore(t.Context(), capRes.Raw, RestoreOptions{DryRun: true})
	assert.NilError(t, err)
	assert.Equal(t, dryRes.DryRun, true)
	assert.Equal(t, dryRes.PlannedCount+dryRes.SkippedCount, len(capRes.Document.Entries))
}
