//go:build !js && !wasip1

package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRenderAndValidateBothPlatforms verifies idempotent manifest generation
// and validation for both macOS launchd and Linux systemd --user.
func TestRenderAndValidateBothPlatforms(t *testing.T) {
	// Verify macOS LaunchAgent plist generation and XML validation.
	base := t.TempDir()
	statePath := filepath.Join(base, "state")
	darwinCfg := Config{
		Executable: "/usr/local/bin/spacewave",
		StatePath:  statePath,
		Platform:   PlatformDarwin,
	}
	plist1, err := Render(darwinCfg)
	if err != nil {
		t.Fatalf("Render(darwin): %v", err)
	}
	plist2, err := Render(darwinCfg)
	if err != nil || plist1 != plist2 {
		t.Fatalf("darwin render not idempotent: err=%v", err)
	}
	if !strings.Contains(plist1, "<string>us.aperture.spacewave</string>") ||
		!strings.Contains(plist1, "<string>--idle-timeout</string>") {
		t.Fatalf("unexpected plist:\n%s", plist1)
	}

	// Verify Linux systemd --user unit generation, root --socket-path placement, and % escaping.
	linuxCfg := Config{
		Executable: "/usr/local/bin/spacewave",
		StatePath:  statePath,
		SocketPath: filepath.Join(statePath, "100%local.sock"),
		Platform:   PlatformLinux,
	}
	unit1, err := Render(linuxCfg)
	if err != nil {
		t.Fatalf("Render(linux): %v", err)
	}
	unit2, err := Render(linuxCfg)
	if err != nil || unit1 != unit2 {
		t.Fatalf("linux render not idempotent: err=%v", err)
	}
	sockIdx := strings.Index(unit1, "--socket-path")
	serveIdx := strings.Index(unit1, " serve ")
	if sockIdx == -1 || serveIdx == -1 || sockIdx > serveIdx {
		t.Fatalf("expected --socket-path before serve in systemd unit:\n%s", unit1)
	}
	if !strings.Contains(unit1, "100%%local.sock") || !strings.Contains(unit1, "UMask=0077") {
		t.Fatalf("unexpected systemd unit:\n%s", unit1)
	}

	// Reject newline injection in config values.
	badCfg := linuxCfg
	badCfg.ExtraArgs = []string{"--foo\nExecStart=/bin/evil"}
	if _, err := Render(badCfg); err == nil {
		t.Fatal("expected newline injection config to be rejected")
	}
}

// TestManagerInstallStatusUninstall verifies 0700 directory enforcement and
// idempotent install/status/uninstall across both platforms with mocked runners.
func TestManagerInstallStatusUninstall(t *testing.T) {
	// Exercise both launchd and systemd --user workflows in isolated temp homes.
	for _, platform := range []Platform{PlatformDarwin, PlatformLinux} {
		t.Run(string(platform), func(t *testing.T) {
			home := t.TempDir()
			statePath := filepath.Join(home, ".spacewave")
			var cmds []string
			active := false
			mgr := &Manager{
				HomeDir: home,
				RunCmd: func(_ context.Context, name string, args ...string) ([]byte, error) {
					cmds = append(cmds, name+" "+strings.Join(args, " "))
					if len(args) > 0 && (args[0] == "bootstrap" || (len(args) > 1 && args[1] == "enable")) {
						active = true
						return []byte("ok\n"), nil
					}
					if len(args) > 0 && (args[0] == "bootout" || (len(args) > 1 && args[1] == "disable")) {
						active = false
						return []byte("ok\n"), nil
					}
					if len(args) > 1 && args[1] == "daemon-reload" {
						return []byte("ok\n"), nil
					}
					if active {
						return []byte("active\n"), nil
					}
					return []byte("inactive\n"), os.ErrNotExist
				},
			}
			cfg := Config{
				Executable: "/usr/local/bin/spacewave",
				StatePath:  statePath,
				Platform:   platform,
			}

			// Install idempotently twice and verify 0700 state ownership.
			unitPath, err := mgr.Install(t.Context(), cfg, true)
			if err != nil {
				t.Fatalf("Install: %v", err)
			}
			if _, err := mgr.Install(t.Context(), cfg, true); err != nil {
				t.Fatalf("second Install: %v", err)
			}
			info, err := os.Stat(statePath)
			if err != nil {
				t.Fatalf("Stat(statePath): %v", err)
			}
			if info.Mode().Perm() != 0o700 {
				t.Fatalf("statePath mode=%04o, want 0700", info.Mode().Perm())
			}

			// Confirm status reports installed and active.
			st, err := mgr.QueryStatus(t.Context(), cfg)
			if err != nil {
				t.Fatalf("QueryStatus: %v", err)
			}
			if !st.Installed || !st.Active || st.UnitPath != unitPath {
				t.Fatalf("unexpected status: %+v", st)
			}

			// Uninstall and confirm manifest is removed and status is inactive.
			if err := mgr.Uninstall(t.Context(), cfg, true); err != nil {
				t.Fatalf("Uninstall: %v", err)
			}
			st, err = mgr.QueryStatus(t.Context(), cfg)
			if err != nil {
				t.Fatalf("QueryStatus after uninstall: %v", err)
			}
			if st.Installed || st.Active {
				t.Fatalf("expected uninstalled/inactive status, got %+v", st)
			}
			if len(cmds) == 0 {
				t.Fatal("expected service manager commands to be invoked")
			}
		})
	}
}
