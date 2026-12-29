package backup_restore

import (
	"strconv"
	"strings"
	"time"

	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// PreflightReport is the read-only one-page summary presented to the user
// before anything is written to the target home directory.
type PreflightReport struct {
	// SnapshotID identifies the BackupSnapshot to restore.
	SnapshotID string
	// MachineID identifies the backed-up machine.
	MachineID string
	// MachineName is the human-readable name of the backed-up machine.
	MachineName string
	// CreatedUnixMs is when the snapshot was sealed, in Unix milliseconds.
	CreatedUnixMs int64
	// BackupSpaceID identifies the Personal Backup Space.
	BackupSpaceID string
	// HomeDir is the canonical target home directory.
	HomeDir string
	// CheckpointPath is the restore state file path used for resume.
	CheckpointPath string
	// Resuming is true when an existing checkpoint for SnapshotID was found.
	Resuming bool
	// CompletedStages lists stages already complete in the existing checkpoint.
	CompletedStages []StageID
	// HostOS is the target operating system (e.g. darwin or linux).
	HostOS string
	// BrewEntryCount is the count of entries in the captured Brewfile.
	BrewEntryCount int
	// ToolchainCount is the count of available toolchains in the manifest.
	ToolchainCount int
	// SecretItems lists portable secret metadata (never plaintext).
	SecretItems []SecretItem
	// HardwareActions lists hardware-bound or skipped secrets to re-enroll manually.
	HardwareActions []ManualAction
	// DotfilePaths lists home-relative dotfile entries to restore in Stage 3.
	DotfilePaths []string
	// DisplacedDotfiles lists existing home-relative dotfiles that will be backed up.
	DisplacedDotfiles []string
	// PickedPreferenceCount is the count of preference domains selected for import.
	PickedPreferenceCount int
	// TotalPreferenceCount is the total count of captured preference domains.
	TotalPreferenceCount int
	// LaunchAgentCount is the count of user-authored LaunchAgents to restore.
	LaunchAgentCount int
	// PersonalFolders lists home-relative personal folders to restore in Stage 5.
	PersonalFolders []string
	// OpenSpaceFolders lists delegated folders whose owning Spaces are currently open.
	OpenSpaceFolders []WaitingSpaceFolder
	// ClosedSpaceFolders lists delegated folders whose owning Spaces are closed.
	ClosedSpaceFolders []WaitingSpaceFolder
	// GitCheckouts lists standalone Git checkout paths to clone in Stage 6.
	GitCheckouts []string
	// GitWarnings lists unpushed-work warnings recorded on the snapshot.
	GitWarnings []*s4wave_backup.GitWorkWarning
	// LostDeviceKey optionally identifies the lost Device to offer retiring after restore.
	LostDeviceKey string
}

// FormatPreflight renders report as a concise one-page checklist before any
// files are written to the target home directory.
func FormatPreflight(report *PreflightReport) string {
	// Guard against nil reports.
	if report == nil {
		return ""
	}
	var b strings.Builder

	// Write the snapshot and target header.
	b.WriteString("Mac Restore Preflight Checklist\n")
	b.WriteString("===============================\n")
	b.WriteString("Snapshot:      " + report.SnapshotID + "\n")
	if report.MachineName != "" || report.MachineID != "" {
		b.WriteString("Machine:       " + report.MachineName)
		if report.MachineID != "" && report.MachineID != report.MachineName {
			b.WriteString(" (" + report.MachineID + ")")
		}
		b.WriteString("\n")
	}
	if report.CreatedUnixMs > 0 {
		created := time.UnixMilli(report.CreatedUnixMs).UTC().Format(time.RFC3339)
		b.WriteString("Captured at:   " + created + "\n")
	}

	// Write target home directory and checkpoint resume status.
	if report.BackupSpaceID != "" {
		b.WriteString("Backup Space:  " + report.BackupSpaceID + "\n")
	}
	b.WriteString("Target home:   " + report.HomeDir + "\n")
	b.WriteString("State file:    " + report.CheckpointPath)
	if report.Resuming {
		b.WriteString(" (resuming; " + strconv.Itoa(len(report.CompletedStages)) + " stage(s) already complete)")
	}
	b.WriteString("\n\n")

	// Summarize Stages 1 and 2 (apps, toolchains, and secrets).
	hostNote := ""
	if report.HostOS != "darwin" {
		hostNote = " (non-macOS host " + report.HostOS + ": will skip with warning)"
	}
	b.WriteString("Stages:\n")
	s1 := strconv.Itoa(report.BrewEntryCount) + " Homebrew entries, " + strconv.Itoa(report.ToolchainCount) + " toolchains"
	s2 := strconv.Itoa(len(report.SecretItems)) + " portable secret(s), " + strconv.Itoa(len(report.HardwareActions)) + " hardware-bound/manual key(s)"
	b.WriteString("  1. Apps & toolchains: " + s1 + hostNote + "\n")
	b.WriteString("  2. Keys & secrets:    " + s2 + "\n")

	// Summarize Stages 3 and 4 (dotfiles and picked settings).
	displacedNote := ""
	if len(report.DisplacedDotfiles) > 0 {
		displacedNote = " (" + strconv.Itoa(len(report.DisplacedDotfiles)) + " existing file(s) will be backed up)"
	}
	prefSummary := strconv.Itoa(report.PickedPreferenceCount) + "/" + strconv.Itoa(report.TotalPreferenceCount)
	b.WriteString("  3. Dotfiles:          " + strconv.Itoa(len(report.DotfilePaths)) + " item(s)" + displacedNote + "\n")
	b.WriteString("  4. Picked settings:   " + prefSummary + " preference domain(s), " + strconv.Itoa(report.LaunchAgentCount) + " LaunchAgent(s)" + hostNote + "\n")

	// Summarize Stages 5 and 6 (personal files and cross-Space/Git checkouts).
	b.WriteString("  5. Personal files:    " + strconv.Itoa(len(report.PersonalFolders)) + " folder(s)\n")
	openCount := strconv.Itoa(len(report.OpenSpaceFolders))
	closedCount := strconv.Itoa(len(report.ClosedSpaceFolders))
	s6 := openCount + " open Space, " + closedCount + " closed Space, " + strconv.Itoa(len(report.GitCheckouts)) + " Git checkout(s)"
	b.WriteString("  6. Cross-Space & Git: " + s6 + "\n")

	// List displaced dotfiles so the user sees what will be moved before approving.
	if len(report.DisplacedDotfiles) > 0 {
		b.WriteString("\nExisting dotfiles to back up before replacing:\n")
		for _, p := range report.DisplacedDotfiles {
			b.WriteString("  - " + p + "\n")
		}
	}

	// List open and closed owning Spaces explicitly.
	if len(report.OpenSpaceFolders) > 0 {
		b.WriteString("\nAvailable Spaces:\n")
		for _, f := range report.OpenSpaceFolders {
			b.WriteString("  - " + f.Path + " (Space " + f.SpaceID + ": open)\n")
		}
	}
	if len(report.ClosedSpaceFolders) > 0 {
		b.WriteString("\nClosed Spaces (will wait; your other files still restore):\n")
		for _, f := range report.ClosedSpaceFolders {
			b.WriteString("  - " + f.Path + " (Space " + f.SpaceID + ": " + f.Reason + ")\n")
		}
	}

	// Note any unpushed-work warnings recorded when the snapshot was captured.
	if len(report.GitWarnings) > 0 {
		b.WriteString("\nUnpushed Git work left behind at backup time:\n")
		for _, w := range report.GitWarnings {
			uncommitted := strconv.FormatUint(uint64(w.GetUncommittedFiles()), 10)
			unpushed := strconv.FormatUint(uint64(w.GetUnpushedCommits()), 10)
			b.WriteString("  - " + w.GetPath() + ": " + uncommitted + " uncommitted, " + unpushed + " unpushed\n")
		}
	}
	if report.LostDeviceKey != "" {
		b.WriteString("\nAfter restore completes, you will be asked whether to retire lost Device " + report.LostDeviceKey + ".\n")
	}
	return b.String()
}

// FormatResult renders res as a clear end-of-restore summary.
func FormatResult(res *Result) string {
	// Guard against nil results.
	if res == nil {
		return ""
	}
	var b strings.Builder

	// Write the headline outcome matching MacBackupJourney.tla.
	switch res.Outcome {
	case OutcomeRestored:
		b.WriteString("Restore complete: Restored\n")
	case OutcomePartiallyRestored:
		b.WriteString("Restore complete: Partially restored (one or more Spaces are closed and waiting)\n")
	default:
		b.WriteString("Restore status: " + string(res.Outcome) + "\n")
	}
	b.WriteString("Snapshot:   " + res.SnapshotID + "\n")
	b.WriteString("Target:     " + res.HomeDir + "\n")
	b.WriteString("State file: " + res.CheckpointPath + "\n\n")

	// Summarize each of the 6 stages.
	b.WriteString("Stage results:\n")
	for _, st := range res.Stages {
		b.WriteString("  " + StageTitle(st.Stage) + ": " + string(st.Status))
		if st.SkippedByResume {
			b.WriteString(" (already completed on earlier run)")
		} else if st.RestoredCount > 0 {
			b.WriteString(" (" + strconv.Itoa(st.RestoredCount) + " item(s))")
		}
		b.WriteString("\n")
	}

	// Report displaced dotfiles, waiting closed Spaces, warnings, and manual actions.
	if len(res.DisplacedFiles) > 0 {
		b.WriteString("\nDisplaced dotfiles backed up to " + res.DisplacedBackupDir + ":\n")
		for _, d := range res.DisplacedFiles {
			b.WriteString("  - " + d.OriginalRelPath + " -> " + d.BackupPath + "\n")
		}
	}
	if len(res.WaitingSpaces) > 0 {
		b.WriteString("\nWaiting closed Spaces (rerun restore once access reopens):\n")
		for _, w := range res.WaitingSpaces {
			b.WriteString("  - " + w.Path + " (Space " + w.SpaceID + "): " + w.Reason + "\n")
		}
	}
	if len(res.Warnings) > 0 {
		b.WriteString("\nWarnings:\n")
		for _, w := range res.Warnings {
			b.WriteString("  - " + w + "\n")
		}
	}
	if len(res.ManualActions) > 0 {
		b.WriteString("\nFollow-up actions for you:\n")
		for _, a := range res.ManualActions {
			b.WriteString("  - [" + a.Category + "] " + a.Item + ": " + a.Detail + "\n")
		}
	}
	return b.String()
}
