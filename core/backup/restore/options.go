package backup_restore

import (
	"time"

	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_macos_preferences "github.com/s4wave/spacewave/core/backup/macos/preferences"
)

// Options configures one Orchestrator preflight or execution pass.
type Options struct {
	// HomeDir is the target home directory receiving restored files.
	HomeDir string
	// CheckpointPath overrides the default checkpoint file path inside HomeDir.
	CheckpointPath string
	// ResetCheckpoint discards any existing checkpoint before running.
	ResetCheckpoint bool
	// HostOS optionally overrides runtime.GOOS for testing macOS vs non-macOS paths.
	HostOS string
	// DisplacedTimestamp optionally fixes the timestamp folder name for displaced dotfiles.
	DisplacedTimestamp string
	// SkipApps skips Homebrew Brewfile restoration in Stage 1.
	SkipApps bool
	// SkipToolchains skips language toolchain restoration in Stage 1.
	SkipToolchains bool
	// PickedPreferenceDomains restricts Stage 4 preference import when non-nil.
	PickedPreferenceDomains map[backup_macos_preferences.DomainKey]bool
	// SkipRunningApps skips importing preferences for currently running macOS apps.
	SkipRunningApps bool
	// SkipRunningCheck disables lsappinfo checks during preference import.
	SkipRunningCheck bool
	// SkipLaunchAgents skips restoring ~/Library/LaunchAgents in Stage 4.
	SkipLaunchAgents bool
	// SkipLaunchAgentBootstrap writes LaunchAgent plists without calling launchctl.
	SkipLaunchAgentBootstrap bool
	// SecretDestinations optionally overrides home-relative paths for secret object keys.
	SecretDestinations map[string]string
	// LostDeviceKey optionally records the lost Device object key for the end-of-restore prompt.
	LostDeviceKey string
	// CommandRunner executes macOS brew/toolchain/defaults/launchctl/git subprocesses.
	CommandRunner backup_macos.CommandRunner
	// CrossSpace restores delegated CrossSpaceRef folders under the operator's Session.
	CrossSpace CrossSpaceRestorer
	// GitCloner clones standalone Git checkouts in Stage 6.
	GitCloner GitCloner
	// Now optionally supplies the clock for checkpoints and displaced-file timestamps.
	Now func() time.Time
	// AfterStage optionally runs after each executed stage (useful for progress
	// reporting or simulating interruption in tests).
	AfterStage func(stage StageID) error
}
