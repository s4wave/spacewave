package backup_macos_launchagent

import (
	"context"
	stderrors "errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_macos_mock "github.com/s4wave/spacewave/core/backup/macos/mock"
	"gotest.tools/v3/assert"
)

const sampleAgentXML = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.example.sync</string>
	<key>Program</key>
	<string>/usr/local/bin/sync-tool</string>
	<key>ProgramArguments</key>
	<array>
		<string>/usr/local/bin/sync-tool</string>
		<string>--daemon</string>
	</array>
</dict>
</plist>
`

const appleAgentXML = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.apple.system.helper</string>
</dict>
</plist>
`

// TestLaunchAgentsCaptureAndRestore verifies capture filtering, binary normalization, atomic write, and launchctl bootstrap.
func TestLaunchAgentsCaptureAndRestore(t *testing.T) {
	// Populate a mock ~/Library/LaunchAgents directory with user XML, binary, Apple, and symlink plists.
	srcHome := t.TempDir()
	srcAgentsDir := filepath.Join(srcHome, "Library", "LaunchAgents")
	assert.NilError(t, os.MkdirAll(srcAgentsDir, 0o750))
	assert.NilError(t, os.WriteFile(filepath.Join(srcAgentsDir, "com.example.sync.plist"), []byte(sampleAgentXML), 0o600))
	assert.NilError(t, os.WriteFile(filepath.Join(srcAgentsDir, "com.example.bin.plist"), []byte("bplist00agent"), 0o600))
	assert.NilError(t, os.WriteFile(filepath.Join(srcAgentsDir, "com.apple.system.plist"), []byte(appleAgentXML), 0o600))
	assert.NilError(t, os.Symlink(filepath.Join(srcAgentsDir, "com.example.sync.plist"), filepath.Join(srcAgentsDir, "com.homebrew.link.plist")))

	// Mock plutil xml1 conversion and launchctl bootstrap with one ReplaceExisting bootout retry.
	runner := backup_macos_mock.NewCommandRunner("plutil", "launchctl")
	runner.OnCommand("plutil -convert xml1 -o - -", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte(sampleAgentXML)}, nil
	})
	agents, err := NewLaunchAgents(runner)
	assert.NilError(t, err)

	// Capture user agents and confirm Apple and symlink entries are skipped with warnings.
	capRes, err := agents.Capture(t.Context(), CaptureOptions{HomeDir: srcHome})
	assert.NilError(t, err)
	assert.Equal(t, len(capRes.Agents), 2)
	assert.Equal(t, capRes.SkippedCount, 2)
	assert.Equal(t, capRes.Agents[1].Label, "com.example.sync")
	assert.Equal(t, capRes.Agents[1].Program, "/usr/local/bin/sync-tool")
	assert.DeepEqual(t, capRes.Agents[1].ProgramArguments, []string{"/usr/local/bin/sync-tool", "--daemon"})

	// Incremental capture reuses both unchanged agents with zero plutil calls.
	prev := make(map[string]Agent, len(capRes.Agents))
	for _, a := range capRes.Agents {
		prev[a.Filename] = a
	}
	runner.ResetCalls()
	incRes, err := agents.Capture(t.Context(), CaptureOptions{
		HomeDir:  srcHome,
		Previous: prev,
	})
	assert.NilError(t, err)
	assert.Equal(t, incRes.ReusedCount, 2)
	assert.Equal(t, runner.CountByName("plutil"), 0)

	// Restore onto a clean destination home and exercise bootout-and-retry on the first agent.
	dstHome := t.TempDir()
	dstBinPath := filepath.Join(dstHome, "Library", "LaunchAgents", "com.example.bin.plist")
	dstSyncPath := filepath.Join(dstHome, "Library", "LaunchAgents", "com.example.sync.plist")
	runner.OnCommand("launchctl bootstrap gui/501 "+dstBinPath, func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{ExitCode: 5, Stderr: []byte("Bootstrap failed: 5: Input/output error\n")}, errors.New("exit status 5")
	})
	runner.OnCommand("launchctl bootout gui/501 "+dstBinPath, func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{}, nil
	})
	runner.OnCommand("launchctl bootstrap gui/501 "+dstBinPath, func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{}, nil
	})
	runner.OnCommand("launchctl bootstrap gui/501 "+dstSyncPath, func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{}, nil
	})

	restoreRes, err := agents.Restore(t.Context(), capRes.Agents, RestoreOptions{
		HomeDir:         dstHome,
		UID:             501,
		ReplaceExisting: true,
	})
	assert.NilError(t, err)
	assert.Equal(t, restoreRes.WrittenCount, 2)
	assert.Equal(t, restoreRes.BootstrappedCount, 2)
	assert.Equal(t, restoreRes.FailedBootstrapCount, 0)

	// Verify restored plists are regular files and never symlinks.
	for _, path := range []string{dstBinPath, dstSyncPath} {
		info, statErr := os.Lstat(path)
		assert.NilError(t, statErr)
		assert.Equal(t, info.Mode()&fs.ModeSymlink, fs.FileMode(0))
		assert.Equal(t, info.Mode().IsRegular(), true)
	}

	// Verify invalid filenames are rejected before touching disk.
	_, err = agents.Restore(t.Context(), []Agent{
		{Filename: "../escape.plist", XML: []byte(sampleAgentXML)},
	}, RestoreOptions{HomeDir: dstHome, UID: 501})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrInvalidAgentFilename))
}

// TestLaunchAgentsSymlinkAndFilenameSecurity verifies ancestor/target symlink rejection and strict filename validation.
func TestLaunchAgentsSymlinkAndFilenameSecurity(t *testing.T) {
	// Reject a symlinked ~/Library ancestor in both Capture and Restore.
	runner := backup_macos_mock.NewCommandRunner("launchctl")
	agents, err := NewLaunchAgents(runner)
	assert.NilError(t, err)
	outsideDir := t.TempDir()

	libSymHome := t.TempDir()
	assert.NilError(t, os.Symlink(outsideDir, filepath.Join(libSymHome, "Library")))
	_, err = agents.Capture(t.Context(), CaptureOptions{HomeDir: libSymHome})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))
	_, err = agents.Restore(t.Context(), []Agent{{Filename: "com.example.sync.plist", XML: []byte(sampleAgentXML)}}, RestoreOptions{HomeDir: libSymHome, UID: 501})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))

	// Reject a symlinked ~/Library/LaunchAgents directory in both Capture and Restore.
	agentsSymHome := t.TempDir()
	assert.NilError(t, os.MkdirAll(filepath.Join(agentsSymHome, "Library"), 0o750))
	assert.NilError(t, os.Symlink(outsideDir, filepath.Join(agentsSymHome, "Library", "LaunchAgents")))
	_, err = agents.Capture(t.Context(), CaptureOptions{HomeDir: agentsSymHome})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))
	_, err = agents.Restore(t.Context(), []Agent{{Filename: "com.example.sync.plist", XML: []byte(sampleAgentXML)}}, RestoreOptions{HomeDir: agentsSymHome, UID: 501})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))

	// Verify target .plist symlink is skipped in skip mode and rejected when FailOnSymlink is true.
	targetSymHome := t.TempDir()
	agentsDir := filepath.Join(targetSymHome, "Library", "LaunchAgents")
	assert.NilError(t, os.MkdirAll(agentsDir, 0o750))
	outsideFile := filepath.Join(outsideDir, "outside.plist")
	assert.NilError(t, os.WriteFile(outsideFile, []byte("original"), 0o600))
	assert.NilError(t, os.Symlink(outsideFile, filepath.Join(agentsDir, "com.example.sync.plist")))

	skipRes, err := agents.Restore(t.Context(), []Agent{{Filename: "com.example.sync.plist", XML: []byte(sampleAgentXML)}}, RestoreOptions{
		HomeDir: targetSymHome,
		UID:     501,
	})
	assert.NilError(t, err)
	assert.Equal(t, skipRes.WrittenCount, 0)
	assert.Equal(t, len(skipRes.Warnings), 1)
	assert.Equal(t, skipRes.Warnings[0].Code, backup_macos.WarningCodeLaunchAgentSkipped)
	afterBytes, readErr := os.ReadFile(outsideFile)
	assert.NilError(t, readErr)
	assert.Equal(t, string(afterBytes), "original")

	_, err = agents.Restore(t.Context(), []Agent{{Filename: "com.example.sync.plist", XML: []byte(sampleAgentXML)}}, RestoreOptions{
		HomeDir:       targetSymHome,
		UID:           501,
		FailOnSymlink: true,
	})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))

	// Reject bare .plist, leading-dash, whitespace, control-char, and path-traversing filenames.
	badNames := []string{
		"",
		".plist",
		"-bad.plist",
		"has space.plist",
		"tab\tname.plist",
		"ctrl\x07.plist",
		"nul\x00.plist",
		"../escape.plist",
		"sub/agent.plist",
	}
	for _, name := range badNames {
		assert.Assert(t, stderrors.Is(ValidateFilename(name), backup_macos.ErrInvalidAgentFilename), "expected ErrInvalidAgentFilename for %q", name)
	}
}
