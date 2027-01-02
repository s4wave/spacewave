//go:build linux

package launcher_install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestLinuxInstallerLifecycle verifies install, concurrent install, desktop
// entry validity, update replacement, and uninstall cleanup on Linux.
func TestLinuxInstallerLifecycle(t *testing.T) {
	// Prepare an isolated XDG data home, download source, and state root.
	tmp := t.TempDir()
	dataHome := filepath.Join(tmp, "xdg-data")
	stateRoot := filepath.Join(tmp, "state")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "marker"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	srcV1 := filepath.Join(tmp, "download-v1")
	if err := os.WriteFile(srcV1, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Run two concurrent first-run installs to confirm lock-free idempotency.
	installer := NewInstallerWithDataHome(dataHome)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			if err := installer.InstallHelper([]byte("helper-v1")); err != nil {
				errs <- err
				return
			}
			if err := installer.InstallLauncher(srcV1, "0.57.34"); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent install failed: %v", err)
	}

	// Confirm installed files, version stamp, and desktop entry metadata.
	if !installer.Installed() {
		t.Fatal("expected installer.Installed() == true")
	}
	verBytes, err := os.ReadFile(installer.VersionFile())
	if err != nil {
		t.Fatalf("read version file: %v", err)
	}
	if got := strings.TrimSpace(string(verBytes)); got != "0.57.34" {
		t.Fatalf("version = %q, want 0.57.34", got)
	}
	desktopBytes, err := os.ReadFile(installer.DesktopEntry())
	if err != nil {
		t.Fatalf("read desktop entry: %v", err)
	}
	if !strings.Contains(string(desktopBytes), "StartupWMClass="+AppID) {
		t.Fatalf("desktop entry missing StartupWMClass=%s:\n%s", AppID, desktopBytes)
	}
	if validator, err := exec.LookPath("desktop-file-validate"); err == nil {
		if out, err := exec.Command(validator, installer.DesktopEntry()).CombinedOutput(); err != nil {
			t.Fatalf("desktop-file-validate failed: %v\n%s", err, out)
		}
	}

	// Apply a staged v2 update and verify helper, version, and launcher swap.
	srcV2 := filepath.Join(tmp, "download-v2")
	if err := os.WriteFile(srcV2, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installer.Update(srcV2, "0.57.35", []byte("helper-v2"), 0); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	verBytes, err = os.ReadFile(installer.VersionFile())
	if err != nil {
		t.Fatalf("read updated version file: %v", err)
	}
	if got := strings.TrimSpace(string(verBytes)); got != "0.57.35" {
		t.Fatalf("updated version = %q, want 0.57.35", got)
	}
	helperBytes, err := os.ReadFile(filepath.Join(installer.Dir(), helperName))
	if err != nil {
		t.Fatalf("read updated helper: %v", err)
	}
	if string(helperBytes) != "helper-v2" {
		t.Fatalf("updated helper = %q, want helper-v2", helperBytes)
	}

	// Uninstall without deleteData keeps stateRoot and removes installed files.
	if err := installer.Uninstall(stateRoot, false); err != nil {
		t.Fatalf("Uninstall(deleteData=false) failed: %v", err)
	}
	if installer.Installed() {
		t.Fatal("expected installer.Installed() == false after uninstall")
	}
	if _, err := os.Stat(installer.DesktopEntry()); !os.IsNotExist(err) {
		t.Fatalf("expected desktop entry removed, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "marker")); err != nil {
		t.Fatalf("expected stateRoot preserved when deleteData=false: %v", err)
	}

	// Uninstall with deleteData removes stateRoot as well.
	if err := installer.Uninstall(stateRoot, true); err != nil {
		t.Fatalf("Uninstall(deleteData=true) failed: %v", err)
	}
	if _, err := os.Stat(stateRoot); !os.IsNotExist(err) {
		t.Fatalf("expected stateRoot removed when deleteData=true, got err=%v", err)
	}
}

// TestRenderDesktopEntryEscapesLauncherPath verifies the Exec keys name a
// launcher whose path holds characters the desktop entry format reserves.
func TestRenderDesktopEntryEscapesLauncherPath(t *testing.T) {
	// Render an entry for a path holding every reserved character.
	entry := renderDesktopEntry("/home/a\\b/\"c\"/$HOME/`d`/100%/spacewave")

	// Require the string escape over the quoted-argument escape in both keys.
	const quoted = `"/home/a\\\\b/\\"c\\"/\\$HOME/` + "\\\\`d\\\\`" + `/100%%/spacewave"`
	for _, line := range []string{"\nExec=" + quoted + " %U\n", "\nExec=" + quoted + " uninstall\n"} {
		if !strings.Contains(entry, line) {
			t.Fatalf("entry lacks %q:\n%s", line, entry)
		}
	}
}
