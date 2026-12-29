package backup_restore

// StageID identifies one of the 6 ordered Mac restore stages.
type StageID string

const (
	// StageAppsAndToolchains is Stage 1: Homebrew Brewfile and language toolchains.
	StageAppsAndToolchains StageID = "apps_and_toolchains"
	// StageKeysAndSecrets is Stage 2: portable sealed spacewave/secret keys.
	StageKeysAndSecrets StageID = "keys_and_secrets"
	// StageDotfiles is Stage 3: shell and editor dotfiles with displaced-file backup.
	StageDotfiles StageID = "dotfiles"
	// StagePickedSettings is Stage 4: cfprefsd-safe macOS preferences and LaunchAgents.
	StagePickedSettings StageID = "picked_settings"
	// StagePersonalFiles is Stage 5: personal folders with symlinks, perms, and xattrs.
	StagePersonalFiles StageID = "personal_files"
	// StageCrossSpaceAndGit is Stage 6: cross-Space delegations and Git checkouts.
	StageCrossSpaceAndGit StageID = "cross_space_and_git"
)

// StageStatus records the completion state of one restore stage.
type StageStatus string

const (
	// StageStatusPending indicates the stage has not finished yet.
	StageStatusPending StageStatus = "pending"
	// StageStatusCompleted indicates the stage completed cleanly.
	StageStatusCompleted StageStatus = "completed"
	// StageStatusPartial indicates all reachable items finished, while one or
	// more closed Spaces are still waiting.
	StageStatusPartial StageStatus = "partial"
	// StageStatusSkipped indicates the stage was intentionally skipped by options.
	StageStatusSkipped StageStatus = "skipped"
)

// Outcome summarizes the overall state of a restore run, matching MacBackupJourney.tla.
type Outcome string

const (
	// OutcomeInProgress indicates restore has not finished all stages yet.
	OutcomeInProgress Outcome = "in_progress"
	// OutcomePartiallyRestored indicates personal files, apps, keys, dotfiles,
	// settings, and open Spaces restored, while one or more closed Spaces wait.
	OutcomePartiallyRestored Outcome = "partly"
	// OutcomeRestored indicates all 6 stages and all referenced Spaces restored.
	OutcomeRestored Outcome = "restored"
)

// AllStages returns the 6 restore stages in strict execution order.
func AllStages() []StageID {
	return []StageID{
		StageAppsAndToolchains,
		StageKeysAndSecrets,
		StageDotfiles,
		StagePickedSettings,
		StagePersonalFiles,
		StageCrossSpaceAndGit,
	}
}

// StageTitle returns the human-readable numbered title for stage.
func StageTitle(stage StageID) string {
	switch stage {
	case StageAppsAndToolchains:
		return "1. Apps & toolchains"
	case StageKeysAndSecrets:
		return "2. Keys & secrets"
	case StageDotfiles:
		return "3. Dotfiles"
	case StagePickedSettings:
		return "4. Picked settings"
	case StagePersonalFiles:
		return "5. Personal files"
	case StageCrossSpaceAndGit:
		return "6. Cross-Space & Git checkouts"
	default:
		return string(stage)
	}
}
