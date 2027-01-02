//go:build !js && !wasip1

package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

// CommandRunner executes an OS service-manager command and returns combined output.
type CommandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Manager installs, queries, and uninstalls user-level standing Spacewave services.
type Manager struct {
	// HomeDir overrides os.UserHomeDir when set.
	HomeDir string
	// RunCmd executes launchctl or systemctl; defaults to exec.CommandContext.
	RunCmd CommandRunner
}

// NewManager constructs a Manager using the current user's home directory.
func NewManager() (*Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil, errors.Wrap(err, "resolve user home directory")
	}
	return &Manager{HomeDir: home, RunCmd: defaultRunCmd}, nil
}

// Install creates private 0700 state directories, writes the validated service
// manifest idempotently, and optionally loads it into the OS service manager.
func (m *Manager) Install(ctx context.Context, cfg Config, load bool) (string, error) {
	// Validate paths, render the manifest, and enforce 0700 state ownership.
	validated, err := validateConfig(cfg)
	if err != nil {
		return "", err
	}
	content, err := Render(validated)
	if err != nil {
		return "", err
	}
	if err := EnsurePrivateStateDirs(validated.StatePath, validated.LogDir); err != nil {
		return "", err
	}

	// Write the manifest file atomically with user-only permissions (0600).
	unitPath, err := UnitPath(validated, m.HomeDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return "", errors.Wrapf(err, "create unit parent dir for %q", unitPath)
	}
	if err := writeFileIdempotent(unitPath, []byte(content), 0o600); err != nil {
		return "", err
	}
	if !load {
		return unitPath, nil
	}

	// Register and start the service under the user's session service manager.
	if err := m.loadUnit(ctx, validated, unitPath); err != nil {
		return unitPath, err
	}
	return unitPath, nil
}

// QueryStatus reports whether the standing service manifest is installed and active.
func (m *Manager) QueryStatus(ctx context.Context, cfg Config) (Status, error) {
	// Resolve the manifest path and check whether it exists on disk.
	unitPath, err := UnitPath(cfg, m.HomeDir)
	if err != nil {
		return Status{}, err
	}
	st := Status{
		Platform:  cfg.effectivePlatform(),
		UnitPath:  unitPath,
		StatePath: cfg.StatePath,
	}
	if _, statErr := os.Stat(unitPath); statErr == nil {
		st.Installed = true
	}

	// Query the OS service manager to determine active state.
	runner := m.runner()
	switch st.Platform {
	case PlatformDarwin:
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), cfg.effectiveLabel())
		out, runErr := runner(ctx, "launchctl", "print", target)
		st.Detail = strings.TrimSpace(string(out))
		st.Active = runErr == nil
	case PlatformLinux:
		unit := filepath.Base(unitPath)
		out, runErr := runner(ctx, "systemctl", "--user", "is-active", unit)
		st.Detail = strings.TrimSpace(string(out))
		st.Active = runErr == nil && st.Detail == "active"
	}
	return st, nil
}

// Uninstall unloads the service (when requested) and removes its manifest file.
func (m *Manager) Uninstall(ctx context.Context, cfg Config, unload bool) error {
	// Resolve the manifest path before unloading or deleting it.
	unitPath, err := UnitPath(cfg, m.HomeDir)
	if err != nil {
		return err
	}
	if unload {
		if err := m.unloadUnit(ctx, cfg, unitPath); err != nil {
			return err
		}
	}

	// Remove the manifest file idempotently, ignoring os.ErrNotExist.
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return errors.Wrapf(err, "remove service manifest %q", unitPath)
	}
	return nil
}

// loadUnit registers and activates the service manifest with launchctl or systemctl.
func (m *Manager) loadUnit(ctx context.Context, cfg Config, unitPath string) error {
	// Dispatch to the platform's user-level service manager.
	runner := m.runner()
	switch cfg.effectivePlatform() {
	case PlatformDarwin:
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		_, _ = runner(ctx, "launchctl", "bootout", domain, unitPath)
		out, err := runner(ctx, "launchctl", "bootstrap", domain, unitPath)
		if err != nil {
			return errors.Wrapf(err, "launchctl bootstrap: %s", strings.TrimSpace(string(out)))
		}
		return nil
	case PlatformLinux:
		if out, err := runner(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return errors.Wrapf(err, "systemctl daemon-reload: %s", strings.TrimSpace(string(out)))
		}
		unit := filepath.Base(unitPath)
		if out, err := runner(ctx, "systemctl", "--user", "enable", "--now", unit); err != nil {
			return errors.Wrapf(err, "systemctl enable --now %s: %s", unit, strings.TrimSpace(string(out)))
		}
		return nil
	default:
		return errors.Errorf("unsupported service platform %q", cfg.effectivePlatform())
	}
}

// unloadUnit stops and unregisters the service manifest from launchctl or systemctl.
func (m *Manager) unloadUnit(ctx context.Context, cfg Config, unitPath string) error {
	// Dispatch to the platform's user-level service manager.
	runner := m.runner()
	switch cfg.effectivePlatform() {
	case PlatformDarwin:
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		_, _ = runner(ctx, "launchctl", "bootout", domain, unitPath)
		return nil
	case PlatformLinux:
		unit := filepath.Base(unitPath)
		_, _ = runner(ctx, "systemctl", "--user", "disable", "--now", unit)
		_, _ = runner(ctx, "systemctl", "--user", "daemon-reload")
		return nil
	default:
		return errors.Errorf("unsupported service platform %q", cfg.effectivePlatform())
	}
}

// runner returns m.RunCmd or defaultRunCmd when unset.
func (m *Manager) runner() CommandRunner {
	if m.RunCmd != nil {
		return m.RunCmd
	}
	return defaultRunCmd
}

// defaultRunCmd executes a service-manager command via os/exec.
func defaultRunCmd(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// writeFileIdempotent replaces path only when content differs, writing via a
// temporary file in the same directory so readers never observe partial files.
func writeFileIdempotent(path string, data []byte, mode os.FileMode) error {
	// Skip rewriting if the exact content is already on disk with safe permissions.
	if existing, err := os.ReadFile(path); err == nil && string(existing) == string(data) {
		return os.Chmod(path, mode)
	}

	// Create a unique temporary file in the destination directory.
	f, err := os.CreateTemp(filepath.Dir(path), ".spacewave-service-*.tmp")
	if err != nil {
		return errors.Wrapf(err, "create temp manifest in %q", filepath.Dir(path))
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()

	// Write the manifest bytes with target permissions and rename into place.
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return errors.Wrapf(err, "chmod temp manifest %q", tmp)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return errors.Wrapf(err, "write temp manifest %q", tmp)
	}
	if err := f.Close(); err != nil {
		return errors.Wrapf(err, "close temp manifest %q", tmp)
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Wrapf(err, "rename manifest %q", path)
	}
	cleanup = false
	return nil
}
