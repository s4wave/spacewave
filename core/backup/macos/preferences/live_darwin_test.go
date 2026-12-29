//go:build darwin

package backup_macos_preferences

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	"gotest.tools/v3/assert"
)

// TestLiveMacOSPreferencesCfprefsdRoundTrip verifies portable and ByHost defaults survive killall cfprefsd.
func TestLiveMacOSPreferencesCfprefsdRoundTrip(t *testing.T) {
	// Generate unique disposable domain names and guarantee cleanup via defaults delete.
	var randBytes [6]byte
	_, err := rand.Read(randBytes[:])
	assert.NilError(t, err)
	suffix := hex.EncodeToString(randBytes[:])
	portableDomain := "com.spacewave.backup.test." + suffix
	byHostDomain := "com.spacewave.backup.byhost." + suffix

	homeDir, err := os.UserHomeDir()
	assert.NilError(t, err)
	execRunner := backup_macos.NewExecCommandRunner()
	counting := &countingCommandRunner{inner: execRunner}
	prefs, err := NewPreferences(counting)
	assert.NilError(t, err)

	// Always delete both disposable domains and remove empty plist stubs after the test completes.
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, _ = execRunner.Run(cleanupCtx, backup_macos.CommandRequest{Name: "defaults", Args: []string{"delete", portableDomain}})
		_, _ = execRunner.Run(cleanupCtx, backup_macos.CommandRequest{Name: "defaults", Args: []string{"-currentHost", "delete", byHostDomain}})
		_ = os.Remove(filepath.Join(homeDir, "Library", "Preferences", portableDomain+".plist"))
		if entries, readErr := os.ReadDir(filepath.Join(homeDir, "Library", "Preferences", "ByHost")); readErr == nil {
			for _, entry := range entries {
				if dom, _, ok := ParseByHostFilename(entry.Name()); ok && dom == byHostDomain {
					_ = os.Remove(filepath.Join(homeDir, "Library", "Preferences", "ByHost", entry.Name()))
				}
			}
		}
	})

	// Seed initial portable and ByHost preference values through defaults write.
	_, err = execRunner.Run(t.Context(), backup_macos.CommandRequest{
		Name: "defaults",
		Args: []string{"write", portableDomain, "Theme", "-string", "solarized-original"},
	})
	assert.NilError(t, err)
	_, err = execRunner.Run(t.Context(), backup_macos.CommandRequest{
		Name: "defaults",
		Args: []string{"-currentHost", "write", byHostDomain, "HostProfile", "-string", "byhost-original"},
	})
	assert.NilError(t, err)

	// Capture only the two disposable domains and confirm XML export succeeds.
	portableKey := DomainKey{Scope: ScopePortable, Domain: portableDomain}
	byHostKey := DomainKey{Scope: ScopeByHost, Domain: byHostDomain}
	include := map[DomainKey]bool{
		portableKey: true,
		byHostKey:   true,
	}
	first, err := prefs.Capture(t.Context(), CaptureOptions{
		HomeDir:        homeDir,
		IncludeDomains: include,
	})
	assert.NilError(t, err)
	assert.Equal(t, first.ExportedCount, 2)
	assert.Equal(t, len(first.Domains), 2)
	assert.Equal(t, counting.defaultsExports.Load(), int64(2))

	// Run an incremental capture with unchanged files and verify zero defaults export calls occur.
	prev := make(map[DomainKey]Domain, len(first.Domains))
	for _, d := range first.Domains {
		prev[d.Key()] = d
	}
	counting.defaultsExports.Store(0)
	second, err := prefs.Capture(t.Context(), CaptureOptions{
		HomeDir:        homeDir,
		Previous:       prev,
		IncludeDomains: include,
	})
	assert.NilError(t, err)
	assert.Equal(t, second.ExportedCount, 0)
	assert.Equal(t, second.ReusedCount, 2)
	assert.Equal(t, counting.defaultsExports.Load(), int64(0))

	// Mutate both domains to different values before restoring.
	_, err = execRunner.Run(t.Context(), backup_macos.CommandRequest{
		Name: "defaults",
		Args: []string{"write", portableDomain, "Theme", "-string", "mutated-value"},
	})
	assert.NilError(t, err)
	_, err = execRunner.Run(t.Context(), backup_macos.CommandRequest{
		Name: "defaults",
		Args: []string{"-currentHost", "write", byHostDomain, "HostProfile", "-string", "mutated-byhost"},
	})
	assert.NilError(t, err)

	// Restore both picked domains through Preferences.Restore.
	restoreRes, err := prefs.Restore(t.Context(), first.Domains, RestoreOptions{
		HomeDir:  homeDir,
		Selected: include,
	})
	assert.NilError(t, err)
	assert.Equal(t, len(restoreRes.ImportedKeys), 2)
	assert.Equal(t, restoreRes.FailedCount, 0)

	// Restart cfprefsd and verify defaults read still returns the restored values.
	_, killErr := execRunner.Run(t.Context(), backup_macos.CommandRequest{Name: "killall", Args: []string{"cfprefsd"}})
	assert.NilError(t, killErr)

	portableRead, err := execRunner.Run(t.Context(), backup_macos.CommandRequest{
		Name: "defaults",
		Args: []string{"read", portableDomain, "Theme"},
	})
	assert.NilError(t, err)
	assert.Equal(t, strings.TrimSpace(string(portableRead.Stdout)), "solarized-original")

	byHostRead, err := execRunner.Run(t.Context(), backup_macos.CommandRequest{
		Name: "defaults",
		Args: []string{"-currentHost", "read", byHostDomain, "HostProfile"},
	})
	assert.NilError(t, err)
	assert.Equal(t, strings.TrimSpace(string(byHostRead.Stdout)), "byhost-original")

	// Confirm ~/Library/Preferences and ByHost contain regular plist files and never symlinks.
	portableInfo, err := os.Lstat(filepath.Join(homeDir, "Library", "Preferences", portableDomain+".plist"))
	assert.NilError(t, err)
	assert.Equal(t, portableInfo.Mode()&fs.ModeSymlink, fs.FileMode(0))
	assert.Equal(t, portableInfo.Mode().IsRegular(), true)

	byHostEntries, err := os.ReadDir(filepath.Join(homeDir, "Library", "Preferences", "ByHost"))
	assert.NilError(t, err)
	foundByHostFile := false
	for _, entry := range byHostEntries {
		dom, _, ok := ParseByHostFilename(entry.Name())
		if !ok || dom != byHostDomain {
			continue
		}
		foundByHostFile = true
		info, statErr := os.Lstat(filepath.Join(homeDir, "Library", "Preferences", "ByHost", entry.Name()))
		assert.NilError(t, statErr)
		assert.Equal(t, info.Mode()&fs.ModeSymlink, fs.FileMode(0))
		assert.Equal(t, info.Mode().IsRegular(), true)
	}
	assert.Equal(t, foundByHostFile, true)
}
