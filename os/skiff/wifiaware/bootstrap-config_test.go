package os_skiff_wifiaware

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/transport/wifiaware"
)

// TestDefaultBootstrapConfigIsOptInDisabled verifies that freshly flashed
// images keep Wi-Fi Aware bootstrap disabled until explicitly opted in.
func TestDefaultBootstrapConfigIsOptInDisabled(t *testing.T) {
	// Verify safe defaults: opt-in disabled, interactive mode, 10m timeout cap.
	cfg := DefaultBootstrapConfig()
	if cfg.Enabled {
		t.Fatal("default bootstrap config must be disabled (opt-in)")
	}
	if cfg.Mode != BootstrapModeInteractive {
		t.Fatalf("expected interactive mode, got %q", cfg.Mode)
	}
	if cfg.Timeout != wifiaware.PairingBeaconTimeout {
		t.Fatalf("expected %s timeout, got %s", wifiaware.PairingBeaconTimeout, cfg.Timeout)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config validation failed: %v", err)
	}
	if _, err := cfg.CLIArgs(); !errors.Is(err, ErrBootstrapDisabled) {
		t.Fatalf("expected ErrBootstrapDisabled when disabled, got: %v", err)
	}

	// Verify enabling opt-in yields the exact "spacewave pair nearby" join args.
	cfg.Enabled = true
	got, err := cfg.CLIArgs()
	if err != nil {
		t.Fatalf("CLIArgs failed when enabled: %v", err)
	}
	want := []string{
		"pair", "nearby", "--join", "--yes",
		"--state-path", DefaultStatePath,
		"--timeout", wifiaware.PairingBeaconTimeout.String(),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected CLIArgs:\ngot:  %v\nwant: %v", got, want)
	}
}

// TestBootstrapConfigRejectsUnattendedSignedAndInvalidBounds verifies that
// unattended signed bootstrap, excessive timeouts, and unsafe paths are rejected.
func TestBootstrapConfigRejectsUnattendedSignedAndInvalidBounds(t *testing.T) {
	// Reject unattended signed bootstrap until Spacewave OS's signed pre-enrollment contract exists.
	unattended := DefaultBootstrapConfig()
	unattended.Enabled = true
	unattended.Mode = BootstrapModeUnattendedSigned
	if err := unattended.Validate(); !errors.Is(err, ErrUnattendedBootstrapUnsupported) {
		t.Fatalf("expected ErrUnattendedBootstrapUnsupported, got: %v", err)
	}
	if _, err := RenderSystemdUnit(unattended); !errors.Is(err, ErrUnattendedBootstrapUnsupported) {
		t.Fatalf("expected RenderSystemdUnit to reject unattended mode, got: %v", err)
	}

	// Reject timeouts exceeding the 10-minute pairing beacon cap or <= 0.
	overCap := DefaultBootstrapConfig()
	overCap.Timeout = 15 * time.Minute
	if err := overCap.Validate(); !errors.Is(err, ErrBootstrapTimeoutOutOfRange) {
		t.Fatalf("expected ErrBootstrapTimeoutOutOfRange for 15m, got: %v", err)
	}
	zeroTimeout := DefaultBootstrapConfig()
	zeroTimeout.Timeout = 0
	if err := zeroTimeout.Validate(); !errors.Is(err, ErrBootstrapTimeoutOutOfRange) {
		t.Fatalf("expected ErrBootstrapTimeoutOutOfRange for 0, got: %v", err)
	}

	// Reject relative paths and newline injection attempts.
	relPath := DefaultBootstrapConfig()
	relPath.StatePath = "relative/state"
	if err := relPath.Validate(); err == nil {
		t.Fatal("expected error for relative state path")
	}
	injected := DefaultBootstrapConfig()
	injected.StatePath = "/var/lib/spacewave\nExecStartPost=/bin/evil"
	if err := injected.Validate(); err == nil {
		t.Fatal("expected error for newline in state path")
	}
}

// TestParseAndLoadBootstrapEnv verifies opt-in environment file parsing and
// missing-file fallback.
func TestParseAndLoadBootstrapEnv(t *testing.T) {
	// Missing file stays safely disabled without returning an error.
	missingPath := filepath.Join(t.TempDir(), "missing.env")
	cfg, found, err := LoadBootstrapEnvFile(missingPath)
	if err != nil || found || cfg.Enabled {
		t.Fatalf("unexpected missing file result: cfg=%+v found=%v err=%v", cfg, found, err)
	}

	// Format an enabled interactive config and write it to a temporary env file.
	enabledCfg := DefaultBootstrapConfig()
	enabledCfg.Enabled = true
	enabledCfg.Timeout = 5 * time.Minute
	enabledCfg.StatePath = "/mnt/persist/spacewave"
	formatted, err := enabledCfg.FormatEnvFile()
	if err != nil {
		t.Fatalf("FormatEnvFile failed: %v", err)
	}
	envPath := filepath.Join(t.TempDir(), "spacewave-wifiaware-bootstrap")
	if err := os.WriteFile(envPath, []byte(formatted), 0o600); err != nil {
		t.Fatal(err)
	}

	// Reload the env file and verify every field round-trips intact.
	parsed, found, err := LoadBootstrapEnvFile(envPath)
	if err != nil || !found {
		t.Fatalf("LoadBootstrapEnvFile failed: found=%v err=%v", found, err)
	}
	if !parsed.Enabled || parsed.Mode != BootstrapModeInteractive || parsed.Timeout != 5*time.Minute || parsed.StatePath != "/mnt/persist/spacewave" {
		t.Fatalf("unexpected parsed config: %+v", parsed)
	}

	// Reject unattended-signed mode and invalid opt-in booleans in env files.
	if _, err := ParseBootstrapEnv("SPACEWAVE_WIFIAWARE_BOOTSTRAP=1\nSPACEWAVE_WIFIAWARE_BOOTSTRAP_MODE=unattended-signed\n"); !errors.Is(err, ErrUnattendedBootstrapUnsupported) {
		t.Fatalf("expected ErrUnattendedBootstrapUnsupported, got: %v", err)
	}
	if _, err := ParseBootstrapEnv("SPACEWAVE_WIFIAWARE_BOOTSTRAP=maybe\n"); err == nil {
		t.Fatal("expected error for invalid boolean opt-in value")
	}
}

// TestCheckedInSkiffOSWiFiAwareBootstrapPackage verifies that the checked-in
// SkiffOS config layer under os/skiff/spacewave/os/wifiaware-bootstrap matches
// the rendered systemd unit, default opt-in-disabled env file, and required
// kernel/buildroot Wi-Fi Aware options.
func TestCheckedInSkiffOSWiFiAwareBootstrapPackage(t *testing.T) {
	// Resolve the checked-in SkiffOS package directory relative to this package.
	pkgDir := filepath.Join("..", "spacewave", "os", "wifiaware-bootstrap")

	// Verify the checked-in systemd unit matches RenderSystemdUnit(DefaultBootstrapConfig()).
	unitPath := filepath.Join(pkgDir, "root_overlay", "etc", "systemd", "system", "spacewave-wifiaware-bootstrap.service")
	unitBytes, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("read checked-in systemd unit: %v", err)
	}
	wantUnit, err := RenderSystemdUnit(DefaultBootstrapConfig())
	if err != nil {
		t.Fatalf("RenderSystemdUnit failed: %v", err)
	}
	if string(unitBytes) != wantUnit {
		t.Fatalf("checked-in systemd unit drifted from RenderSystemdUnit:\ngot:\n%s\nwant:\n%s", string(unitBytes), wantUnit)
	}
	if err := ValidateSystemdUnit(string(unitBytes)); err != nil {
		t.Fatalf("checked-in systemd unit failed validation: %v", err)
	}

	// Verify the checked-in default env file is opt-in disabled and matches FormatEnvFile.
	envPath := filepath.Join(pkgDir, "root_overlay", "etc", "default", "spacewave-wifiaware-bootstrap")
	envCfg, found, err := LoadBootstrapEnvFile(envPath)
	if err != nil || !found {
		t.Fatalf("load checked-in env file failed: found=%v err=%v", found, err)
	}
	if envCfg.Enabled {
		t.Fatal("checked-in default env file must keep SPACEWAVE_WIFIAWARE_BOOTSTRAP=0 (opt-in)")
	}
	if envCfg.Mode != BootstrapModeInteractive {
		t.Fatalf("expected interactive mode in checked-in env file, got %q", envCfg.Mode)
	}

	// Verify kernel, buildroot, and metadata fragments carry Wi-Fi Aware prerequisites.
	kernelBytes, err := os.ReadFile(filepath.Join(pkgDir, "kernel", "wifiaware-bootstrap"))
	if err != nil {
		t.Fatalf("read kernel fragment: %v", err)
	}
	for _, needle := range []string{"CONFIG_CFG80211=y", "CONFIG_MAC80211=y", "CONFIG_IPV6=y"} {
		if !strings.Contains(string(kernelBytes), needle) {
			t.Fatalf("kernel fragment missing %q", needle)
		}
	}
	buildrootBytes, err := os.ReadFile(filepath.Join(pkgDir, "buildroot", "wifiaware-bootstrap"))
	if err != nil {
		t.Fatalf("read buildroot fragment: %v", err)
	}
	for _, needle := range []string{"BR2_PACKAGE_WPA_SUPPLICANT=y", "BR2_PACKAGE_WPA_SUPPLICANT_NL80211=y", "BR2_PACKAGE_IW=y"} {
		if !strings.Contains(string(buildrootBytes), needle) {
			t.Fatalf("buildroot fragment missing %q", needle)
		}
	}
	descBytes, err := os.ReadFile(filepath.Join(pkgDir, "metadata", "description"))
	if err != nil || strings.TrimSpace(string(descBytes)) == "" {
		t.Fatalf("missing or empty metadata/description: err=%v", err)
	}
}

// TestBootstrapConfigRejectsSubSecondTimeout requires the lower bound the
// timeout error names.
func TestBootstrapConfigRejectsSubSecondTimeout(t *testing.T) {
	cfg := DefaultBootstrapConfig()
	cfg.Timeout = time.Millisecond
	if err := cfg.Validate(); !errors.Is(err, ErrBootstrapTimeoutOutOfRange) {
		t.Fatalf("1ms timeout error = %v, want ErrBootstrapTimeoutOutOfRange", err)
	}
	cfg.Timeout = time.Second
	if err := cfg.Validate(); err != nil {
		t.Fatalf("1s timeout: %v", err)
	}
}
