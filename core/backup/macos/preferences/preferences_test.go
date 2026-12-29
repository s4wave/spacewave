package backup_macos_preferences

import (
	"context"
	stderrors "errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_macos_mock "github.com/s4wave/spacewave/core/backup/macos/mock"
	"gotest.tools/v3/assert"
)

const samplePlistXML = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>theme</key>
	<string>dark</string>
</dict>
</plist>
`

// TestPreferencesCaptureIncrementalSkipsUnchanged verifies (mtime, size) reuse skips defaults subprocesses.
func TestPreferencesCaptureIncrementalSkipsUnchanged(t *testing.T) {
	// Populate a mock ~/Library/Preferences tree with portable, ByHost, GlobalPreferences, and a symlink.
	homeDir := t.TempDir()
	prefsDir := filepath.Join(homeDir, "Library", "Preferences")
	byHostDir := filepath.Join(prefsDir, "ByHost")
	assert.NilError(t, os.MkdirAll(byHostDir, 0o750))

	editorPlist := filepath.Join(prefsDir, "com.example.editor.plist")
	dockPlist := filepath.Join(prefsDir, "com.apple.dock.plist")
	globalPlist := filepath.Join(prefsDir, ".GlobalPreferences.plist")
	byHostPlist := filepath.Join(byHostDir, "com.example.editor.11111111-2222-3333-4444-555555555555.plist")
	symlinkPlist := filepath.Join(prefsDir, "com.mackup.linked.plist")
	assert.NilError(t, os.WriteFile(editorPlist, []byte("bplist00stub"), 0o600))
	assert.NilError(t, os.WriteFile(dockPlist, []byte("bplist00dock"), 0o600))
	assert.NilError(t, os.WriteFile(globalPlist, []byte("bplist00glob"), 0o600))
	assert.NilError(t, os.WriteFile(byHostPlist, []byte("bplist00host"), 0o600))
	assert.NilError(t, os.Symlink(editorPlist, symlinkPlist))

	// Mock defaults export (returning binary plist for one domain to exercise plutil xml1 conversion).
	runner := backup_macos_mock.NewCommandRunner("defaults", "plutil")
	runner.OnCommand("defaults export com.example.editor -", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("bplist00binary")}, nil
	})
	runner.OnCommand("plutil -convert xml1 -o - -", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte(samplePlistXML)}, nil
	})
	runner.SetDefault(func(_ context.Context, req backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		assert.Equal(t, req.Name, "defaults")
		return backup_macos.CommandResult{Stdout: []byte(samplePlistXML)}, nil
	})

	// First pass exports all 4 regular domains, normalizes binary output, and skips the symlink.
	prefs, err := NewPreferences(runner)
	assert.NilError(t, err)
	first, err := prefs.Capture(t.Context(), CaptureOptions{HomeDir: homeDir})
	assert.NilError(t, err)
	assert.Equal(t, first.ExportedCount, 4)
	assert.Equal(t, first.ReusedCount, 0)
	assert.Equal(t, first.SkippedCount, 1)
	assert.Equal(t, runner.CountByName("defaults"), 4)
	assert.Equal(t, runner.CountByName("plutil"), 1)
	assert.Equal(t, len(first.Warnings), 1)
	assert.Equal(t, first.Warnings[0].Code, backup_macos.WarningCodePreferenceSymlinkSkipped)

	// Verify classification defaults: third-party portable ticked, system and ByHost unticked.
	prevMap := make(map[DomainKey]Domain, len(first.Domains))
	for _, d := range first.Domains {
		prevMap[d.Key()] = d
	}
	assert.Equal(t, prevMap[DomainKey{Scope: ScopePortable, Domain: "com.example.editor"}].DefaultSelected, true)
	assert.Equal(t, prevMap[DomainKey{Scope: ScopePortable, Domain: "com.apple.dock"}].DefaultSelected, false)
	assert.Equal(t, prevMap[DomainKey{Scope: ScopePortable, Domain: "NSGlobalDomain"}].DefaultSelected, false)
	assert.Equal(t, prevMap[DomainKey{Scope: ScopeByHost, Domain: "com.example.editor"}].DefaultSelected, false)

	// Second pass with unchanged files must spawn zero defaults subprocesses.
	runner.ResetCalls()
	second, err := prefs.Capture(t.Context(), CaptureOptions{
		HomeDir:  homeDir,
		Previous: prevMap,
	})
	assert.NilError(t, err)
	assert.Equal(t, second.ExportedCount, 0)
	assert.Equal(t, second.ReusedCount, 4)
	assert.Equal(t, runner.CountByName("defaults"), 0)

	// Touch and resize one backing plist; third pass must export only that one domain.
	assert.NilError(t, os.WriteFile(editorPlist, []byte("bplist00stub-changed"), 0o600))
	future := time.Now().Add(2 * time.Second)
	assert.NilError(t, os.Chtimes(editorPlist, future, future))
	runner.ResetCalls()
	third, err := prefs.Capture(t.Context(), CaptureOptions{
		HomeDir:  homeDir,
		Previous: prevMap,
	})
	assert.NilError(t, err)
	assert.Equal(t, third.ExportedCount, 1)
	assert.Equal(t, third.ReusedCount, 3)
	assert.Equal(t, runner.CountByName("defaults"), 1)
}

// TestPreferencesRestorePickedRunningAndNoSymlinks verifies picked-only import, running-app warnings, and symlink safety.
func TestPreferencesRestorePickedRunningAndNoSymlinks(t *testing.T) {
	// Set up a temp home directory with one symlink trap inside Preferences.
	homeDir := t.TempDir()
	prefsDir := filepath.Join(homeDir, "Library", "Preferences")
	assert.NilError(t, os.MkdirAll(prefsDir, 0o750))
	symlinkTarget := filepath.Join(homeDir, "outside.plist")
	assert.NilError(t, os.WriteFile(symlinkTarget, []byte(samplePlistXML), 0o600))
	assert.NilError(t, os.Symlink(symlinkTarget, filepath.Join(prefsDir, "com.example.symlink.plist")))

	// Mock lsappinfo reporting com.example.running as an active app, plus defaults import.
	runner := backup_macos_mock.NewCommandRunner("defaults", "lsappinfo")
	runner.OnCommand("lsappinfo list", func(_ context.Context, _ backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return backup_macos.CommandResult{Stdout: []byte("1) \"App\" bundleID=\"com.example.running\"\n")}, nil
	})
	var importedArgs [][]string
	runner.OnCommand("defaults", func(_ context.Context, req backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		importedArgs = append(importedArgs, req.Args)
		assert.Assert(t, len(req.Stdin) > 0)
		return backup_macos.CommandResult{}, nil
	})

	// Restore picked portable and ByHost domains while leaving com.apple.dock unselected.
	domains := []Domain{
		{Scope: ScopePortable, Domain: "com.example.closed", XML: []byte(samplePlistXML)},
		{Scope: ScopeByHost, Domain: "com.example.host", XML: []byte(samplePlistXML)},
		{Scope: ScopePortable, Domain: "com.example.running", XML: []byte(samplePlistXML)},
		{Scope: ScopePortable, Domain: "com.example.symlink", XML: []byte(samplePlistXML)},
		{Scope: ScopePortable, Domain: "com.apple.dock", XML: []byte(samplePlistXML)},
	}
	selected := map[DomainKey]bool{
		{Scope: ScopePortable, Domain: "com.example.closed"}:  true,
		{Scope: ScopeByHost, Domain: "com.example.host"}:      true,
		{Scope: ScopePortable, Domain: "com.example.running"}: true,
		{Scope: ScopePortable, Domain: "com.example.symlink"}: true,
	}

	prefs, err := NewPreferences(runner)
	assert.NilError(t, err)
	res, err := prefs.Restore(t.Context(), domains, RestoreOptions{
		HomeDir:         homeDir,
		Selected:        selected,
		SkipRunningApps: true,
	})
	assert.NilError(t, err)
	assert.Equal(t, len(res.ImportedKeys), 2)
	assert.Equal(t, res.SkippedUnselectedCount, 1)
	assert.Equal(t, res.SkippedRunningCount, 1)
	assert.Equal(t, res.SkippedSymlinkCount, 1)
	assert.DeepEqual(t, importedArgs, [][]string{
		{"-currentHost", "import", "com.example.host", "-"},
		{"import", "com.example.closed", "-"},
	})

	// Confirm FailOnSymlink returns ErrSymlinkTarget when requested.
	_, err = prefs.Restore(t.Context(), []Domain{
		{Scope: ScopePortable, Domain: "com.example.symlink", XML: []byte(samplePlistXML)},
	}, RestoreOptions{
		HomeDir:          homeDir,
		SkipRunningCheck: true,
		FailOnSymlink:    true,
	})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))
}

// TestParseByHostFilenameAndDomainValidation verifies ByHost filename parsing and unsafe domain rejection.
func TestParseByHostFilenameAndDomainValidation(t *testing.T) {
	// Verify UUID, legacy 12-hex MAC, and .GlobalPreferences ByHost filenames.
	dom, hostID, ok := ParseByHostFilename("com.example.app.AABBCCDD-1122-3344-5566-778899AABBCC.plist")
	assert.Equal(t, ok, true)
	assert.Equal(t, dom, "com.example.app")
	assert.Equal(t, hostID, "AABBCCDD-1122-3344-5566-778899AABBCC")

	dom, hostID, ok = ParseByHostFilename(".GlobalPreferences.001122aabbcc.plist")
	assert.Equal(t, ok, true)
	assert.Equal(t, dom, "NSGlobalDomain")
	assert.Equal(t, hostID, "001122aabbcc")

	_, _, ok = ParseByHostFilename("com.example.not-a-uuid.plist")
	assert.Equal(t, ok, false)

	// Reject empty, flag-like, or path-traversing domains.
	assert.Assert(t, stderrors.Is(ValidateDomainName(""), backup_macos.ErrEmptyDomain))
	assert.Assert(t, stderrors.Is(ValidateDomainName("-currentHost"), backup_macos.ErrInvalidDomain))
	assert.Assert(t, stderrors.Is(ValidateDomainName("../escape"), backup_macos.ErrInvalidDomain))
	assert.Assert(t, stderrors.Is(ValidateDomainName("a/b"), backup_macos.ErrInvalidDomain))
}

// TestPreferencesAncestorSymlinksRejected verifies symlinked Library, Preferences, and ByHost directories are rejected.
func TestPreferencesAncestorSymlinksRejected(t *testing.T) {
	// Reject a symlinked ~/Library directory in both Capture and Restore.
	runner := backup_macos_mock.NewCommandRunner("defaults")
	prefs, err := NewPreferences(runner)
	assert.NilError(t, err)
	outsideDir := t.TempDir()

	libSymHome := t.TempDir()
	assert.NilError(t, os.Symlink(outsideDir, filepath.Join(libSymHome, "Library")))
	_, err = prefs.Capture(t.Context(), CaptureOptions{HomeDir: libSymHome})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))
	_, err = prefs.Restore(t.Context(), []Domain{{Scope: ScopePortable, Domain: "com.example.app", XML: []byte(samplePlistXML)}}, RestoreOptions{
		HomeDir:          libSymHome,
		SkipRunningCheck: true,
	})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))

	// Reject a symlinked ~/Library/Preferences directory in both Capture and Restore.
	prefsSymHome := t.TempDir()
	assert.NilError(t, os.MkdirAll(filepath.Join(prefsSymHome, "Library"), 0o750))
	assert.NilError(t, os.Symlink(outsideDir, filepath.Join(prefsSymHome, "Library", "Preferences")))
	_, err = prefs.Capture(t.Context(), CaptureOptions{HomeDir: prefsSymHome})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))
	_, err = prefs.Restore(t.Context(), []Domain{{Scope: ScopePortable, Domain: "com.example.app", XML: []byte(samplePlistXML)}}, RestoreOptions{
		HomeDir:          prefsSymHome,
		SkipRunningCheck: true,
	})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))

	// Reject a symlinked ~/Library/Preferences/ByHost directory in Capture and ByHost Restore.
	byHostSymHome := t.TempDir()
	assert.NilError(t, os.MkdirAll(filepath.Join(byHostSymHome, "Library", "Preferences"), 0o750))
	assert.NilError(t, os.Symlink(outsideDir, filepath.Join(byHostSymHome, "Library", "Preferences", "ByHost")))
	_, err = prefs.Capture(t.Context(), CaptureOptions{HomeDir: byHostSymHome})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))
	_, err = prefs.Restore(t.Context(), []Domain{{Scope: ScopeByHost, Domain: "com.example.app", XML: []byte(samplePlistXML)}}, RestoreOptions{
		HomeDir:          byHostSymHome,
		SkipRunningCheck: true,
		FailOnSymlink:    true,
	})
	assert.Assert(t, stderrors.Is(err, backup_macos.ErrSymlinkTarget))
}
