//go:build !js && !wasip1

// Package service generates, validates, installs, and inspects user-level OS
// standing service manifests (launchd LaunchAgent on macOS, systemd --user on
// Linux) for the Spacewave daemon.
package service

import (
	"runtime"
	"time"
)

const (
	// DefaultLaunchdLabel identifies the macOS user LaunchAgent for spacewave serve.
	DefaultLaunchdLabel = "us.aperture.spacewave"
	// DefaultSystemdUnit identifies the Linux systemd --user service unit.
	DefaultSystemdUnit = "spacewave.service"
)

// Platform identifies the host service manager format.
type Platform string

const (
	// PlatformDarwin renders and manages a macOS launchd LaunchAgent plist.
	PlatformDarwin Platform = "darwin"
	// PlatformLinux renders and manages a Linux systemd --user unit file.
	PlatformLinux Platform = "linux"
)

// CurrentPlatform returns the service Platform for the running operating system.
func CurrentPlatform() Platform {
	switch runtime.GOOS {
	case "darwin":
		return PlatformDarwin
	default:
		return PlatformLinux
	}
}

// Config configures a user-level standing Spacewave daemon service.
type Config struct {
	// Executable is the absolute path to the spacewave CLI binary.
	Executable string
	// StatePath is the canonical 0700 state root directory for spacewave serve.
	StatePath string
	// SocketPath optionally overrides the default daemon Unix socket path.
	SocketPath string
	// LogDir is the private directory holding service stdout/stderr logs.
	LogDir string
	// Label overrides DefaultLaunchdLabel (macOS) or unit base name (Linux).
	Label string
	// IdleTimeout overrides the standing daemon idle timeout (0 disables idle exit).
	IdleTimeout time.Duration
	// ExtraArgs appends optional flags to the spacewave serve invocation.
	ExtraArgs []string
	// Platform selects darwin (launchd) or linux (systemd); defaults to CurrentPlatform().
	Platform Platform
}

// effectivePlatform returns cfg.Platform or CurrentPlatform() when unset.
func (cfg Config) effectivePlatform() Platform {
	if cfg.Platform != "" {
		return cfg.Platform
	}
	return CurrentPlatform()
}

// effectiveLabel returns the launchd label or systemd unit name for cfg.
func (cfg Config) effectiveLabel() string {
	if cfg.Label != "" {
		return cfg.Label
	}
	if cfg.effectivePlatform() == PlatformDarwin {
		return DefaultLaunchdLabel
	}
	return DefaultSystemdUnit
}

// serveArgs builds the spacewave serve command-line arguments for cfg.
// Root flags (--state-path, --socket-path) precede the "serve" subcommand.
func (cfg Config) serveArgs() []string {
	// Place root app flags before "serve" and serve-specific flags after it.
	args := []string{"--state-path", cfg.StatePath}
	if cfg.SocketPath != "" {
		args = append(args, "--socket-path", cfg.SocketPath)
	}
	args = append(args, "serve", "--idle-timeout", cfg.IdleTimeout.String())
	args = append(args, cfg.ExtraArgs...)
	return args
}
