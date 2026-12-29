package backup_macos

// WarningCode classifies a non-fatal condition recorded during macOS capture
// or restore so callers can surface actionable feedback per item.
type WarningCode string

const (
	// WarningCodeBrewMissing indicates Homebrew is not installed on PATH.
	WarningCodeBrewMissing WarningCode = "brew_missing"
	// WarningCodeBrewDumpFallback indicates brew bundle dump retried without a failing option.
	WarningCodeBrewDumpFallback WarningCode = "brew_dump_fallback"
	// WarningCodeBrewDeprecated indicates a Homebrew formula or cask is deprecated.
	WarningCodeBrewDeprecated WarningCode = "brew_deprecated"
	// WarningCodeBrewDisabled indicates a Homebrew formula or cask is disabled.
	WarningCodeBrewDisabled WarningCode = "brew_disabled"
	// WarningCodeBrewInstallFailed indicates a Homebrew item failed to install.
	WarningCodeBrewInstallFailed WarningCode = "brew_install_failed"
	// WarningCodeMasMissing indicates the mas CLI is not installed for Mac App Store items.
	WarningCodeMasMissing WarningCode = "mas_missing"
	// WarningCodeMasNotSignedIn indicates the user is not signed in to the Mac App Store.
	WarningCodeMasNotSignedIn WarningCode = "mas_not_signed_in"
	// WarningCodeMasInstallFailed indicates a Mac App Store entry failed to install.
	WarningCodeMasInstallFailed WarningCode = "mas_install_failed"
	// WarningCodeToolchainMissing indicates a language toolchain binary is not installed.
	WarningCodeToolchainMissing WarningCode = "toolchain_missing"
	// WarningCodeToolchainCommandFailed indicates a toolchain capture or install command failed.
	WarningCodeToolchainCommandFailed WarningCode = "toolchain_command_failed"
	// WarningCodePreferenceUnreadable indicates a preference plist could not be read.
	WarningCodePreferenceUnreadable WarningCode = "preference_unreadable"
	// WarningCodePreferenceExportFailed indicates defaults export failed for a domain.
	WarningCodePreferenceExportFailed WarningCode = "preference_export_failed"
	// WarningCodePreferenceSymlinkSkipped indicates a symlink in Preferences was skipped.
	WarningCodePreferenceSymlinkSkipped WarningCode = "preference_symlink_skipped"
	// WarningCodePreferenceAppRunning indicates the target app for a domain is currently running.
	WarningCodePreferenceAppRunning WarningCode = "preference_app_running"
	// WarningCodePreferenceImportFailed indicates defaults import failed for a domain.
	WarningCodePreferenceImportFailed WarningCode = "preference_import_failed"
	// WarningCodeLaunchAgentSkipped indicates a LaunchAgent plist was skipped.
	WarningCodeLaunchAgentSkipped WarningCode = "launch_agent_skipped"
	// WarningCodeLaunchAgentBootstrapFailed indicates launchctl bootstrap failed for an agent.
	WarningCodeLaunchAgentBootstrapFailed WarningCode = "launch_agent_bootstrap_failed"
)

// Warning records one non-fatal item-level issue encountered during capture or restore.
type Warning struct {
	// Code identifies the warning category for callers and UI rendering.
	Code WarningCode
	// Item names the affected package, toolchain, preference domain, or LaunchAgent.
	Item string
	// Detail carries a short human-readable explanation of the condition.
	Detail string
}
