package backup_restore

import (
	"cmp"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_macos_brew "github.com/s4wave/spacewave/core/backup/macos/brew"
	backup_macos_launchagent "github.com/s4wave/spacewave/core/backup/macos/launchagent"
	backup_macos_preferences "github.com/s4wave/spacewave/core/backup/macos/preferences"
	backup_macos_toolchain "github.com/s4wave/spacewave/core/backup/macos/toolchain"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// Orchestrator plans and executes a resumable 6-stage Mac restore under the
// operator's Session with displaced-dotfile backup and graceful partial
// restore across closed owning Spaces.
type Orchestrator struct {
	// source supplies the snapshot, secrets, UnixFS trees, and macOS manifests.
	source SnapshotSource

	// opts holds caller configuration and injected adapters.
	opts Options

	// runner executes macOS host commands and git clones.
	runner backup_macos.CommandRunner

	// gitCloner clones standalone Git checkouts in Stage 6.
	gitCloner GitCloner

	// now returns the current time for timestamps and checkpoints.
	now func() time.Time

	// hostOS identifies the target operating system (defaults to runtime.GOOS).
	hostOS string
}

// NewOrchestrator validates source and opts and constructs an Orchestrator.
func NewOrchestrator(source SnapshotSource, opts Options) (*Orchestrator, error) {
	// Require a SnapshotSource and target HomeDir before running preflight or execute.
	if source == nil {
		return nil, ErrSourceRequired
	}
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, ErrHomeDirRequired
	}

	// Supply default subprocess, Git clone, clock, and host OS adapters.
	runner := opts.CommandRunner
	if runner == nil {
		runner = backup_macos.NewExecCommandRunner()
	}
	cloner := opts.GitCloner
	if cloner == nil {
		cloner = NewExecGitCloner(runner)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	hostOS := cmp.Or(strings.TrimSpace(opts.HostOS), runtime.GOOS)
	return &Orchestrator{
		source:    source,
		opts:      opts,
		runner:    runner,
		gitCloner: cloner,
		now:       nowFn,
		hostOS:    hostOS,
	}, nil
}

// Preflight inspects the snapshot, target home directory, existing checkpoint,
// displaced dotfiles, and Space access without writing anything to disk.
func (o *Orchestrator) Preflight(ctx context.Context) (*PreflightReport, error) {
	// Canonicalize the target home directory and load the BackupSnapshot.
	canonHome, err := CanonicalizeHomeDir(o.opts.HomeDir)
	if err != nil {
		return nil, err
	}
	snap, err := o.source.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if snap == nil {
		return nil, ErrSnapshotRequired
	}

	// Inspect any existing checkpoint to report resume progress and guard against mismatch.
	cpPath, err := o.resolveCheckpointPath(canonHome)
	if err != nil {
		return nil, err
	}
	var existingCP *Checkpoint
	if !o.opts.ResetCheckpoint {
		existingCP, err = LoadCheckpoint(cpPath)
		if err != nil {
			return nil, err
		}
		if existingCP != nil && existingCP.SnapshotID != snap.GetSnapshotId() {
			return nil, errors.Wrapf(
				ErrSnapshotMismatch,
				"checkpoint has snapshot %q, requested %q (use ResetCheckpoint to start fresh)",
				existingCP.SnapshotID,
				snap.GetSnapshotId(),
			)
		}
	}

	// Collect Stage 1 and Stage 4 macOS manifest counts without invoking subprocesses.
	brewCount := 0
	if !o.opts.SkipApps {
		if rawBrew, ok, err := o.source.ReadBrewfile(ctx); err != nil {
			return nil, err
		} else if ok {
			if doc, parseErr := backup_macos_brew.ParseBrewfile(rawBrew); parseErr == nil {
				brewCount = len(doc.Entries)
			}
		}
	}
	toolchainCount := 0
	if !o.opts.SkipToolchains {
		if manifest, ok, err := o.source.ReadToolchainManifest(ctx); err != nil {
			return nil, err
		} else if ok && manifest != nil {
			for _, rec := range manifest.Records {
				if rec.Available {
					toolchainCount++
				}
			}
		}
	}

	// Collect Stage 4 preference domain and LaunchAgent counts.
	domains, err := o.source.ReadPreferences(ctx)
	if err != nil {
		return nil, err
	}
	selectedDomains := o.selectPreferenceDomains(domains)
	agents, err := o.source.ReadLaunchAgents(ctx)
	if err != nil {
		return nil, err
	}
	agentCount := len(agents)
	if o.opts.SkipLaunchAgents {
		agentCount = 0
	}

	// Inspect Stage 2 secret metadata (zero plaintext reads during preflight).
	secretItems, hardwareActions, err := o.source.ListSecrets(ctx)
	if err != nil {
		return nil, err
	}

	// Inspect Stage 3 dotfiles (identifying existing files that will be displaced)
	// and Stage 5 personal folders.
	var dotfilePaths []string
	var displacedDotfiles []string
	var personalFolders []string
	for _, cf := range snap.GetCapturedFolders() {
		cleanRel, err := CleanHomeRelPath(cf.GetPath())
		if err != nil {
			return nil, err
		}
		switch cf.GetDisposition() {
		case s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES:
			dotfilePaths = append(dotfilePaths, cleanRel)
			alreadyRestored := existingCP != nil && (existingCP.IsStageDone(StageDotfiles) || existingCP.IsItemCompleted(StageDotfiles, cleanRel))
			if !alreadyRestored {
				destPath := filepath.Join(canonHome, filepath.FromSlash(cleanRel))
				if _, statErr := os.Lstat(destPath); statErr == nil {
					displacedDotfiles = append(displacedDotfiles, cleanRel)
				}
			}
		case s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES:
			personalFolders = append(personalFolders, cleanRel)
		}
	}
	slices.Sort(dotfilePaths)
	slices.Sort(displacedDotfiles)
	slices.Sort(personalFolders)

	// Probe each delegated owning Space once to report open vs closed Spaces.
	spaceStatus := make(map[string]SpaceAccessStatus)
	var openSpaces []WaitingSpaceFolder
	var closedSpaces []WaitingSpaceFolder
	for _, df := range snap.GetDelegatedFolders() {
		spaceID := strings.TrimSpace(df.GetRef().GetSpaceId())
		status, seen := spaceStatus[spaceID]
		if !seen {
			if o.opts.CrossSpace != nil {
				status = o.opts.CrossSpace.CheckSpaceAccess(ctx, spaceID)
			} else {
				status = SpaceAccessStatus{
					SpaceID:   spaceID,
					Available: false,
					Reason:    "no Session connected to access owning Space",
				}
			}
			spaceStatus[spaceID] = status
		}
		entry := WaitingSpaceFolder{
			Path:      df.GetPath(),
			SpaceID:   spaceID,
			ObjectKey: df.GetRef().GetObjectKey(),
			Reason:    status.Reason,
		}
		if status.Available {
			openSpaces = append(openSpaces, entry)
		} else {
			closedSpaces = append(closedSpaces, entry)
		}
	}

	// Collect standalone Git checkout paths and assemble the one-page report.
	gitCheckouts := make([]string, 0, len(snap.GetGitCheckouts()))
	for _, gc := range snap.GetGitCheckouts() {
		gitCheckouts = append(gitCheckouts, gc.GetPath())
	}
	slices.Sort(gitCheckouts)
	report := &PreflightReport{
		SnapshotID:            snap.GetSnapshotId(),
		MachineID:             snap.GetMachineId(),
		MachineName:           snap.GetMachineName(),
		CreatedUnixMs:         snap.GetCreatedUnixMs(),
		BackupSpaceID:         o.source.BackupSpaceID(),
		HomeDir:               canonHome,
		CheckpointPath:        cpPath,
		Resuming:              existingCP != nil,
		HostOS:                o.hostOS,
		BrewEntryCount:        brewCount,
		ToolchainCount:        toolchainCount,
		SecretItems:           secretItems,
		HardwareActions:       hardwareActions,
		DotfilePaths:          dotfilePaths,
		DisplacedDotfiles:     displacedDotfiles,
		PickedPreferenceCount: len(selectedDomains),
		TotalPreferenceCount:  len(domains),
		LaunchAgentCount:      agentCount,
		PersonalFolders:       personalFolders,
		OpenSpaceFolders:      openSpaces,
		ClosedSpaceFolders:    closedSpaces,
		GitCheckouts:          gitCheckouts,
		GitWarnings:           snap.GetGitWarnings(),
		LostDeviceKey:         strings.TrimSpace(o.opts.LostDeviceKey),
	}
	if existingCP != nil {
		report.CompletedStages = existingCP.CompletedStages()
	}
	return report, nil
}

// Execute runs all 6 restore stages in strict order, persisting checkpoint
// state atomically so any interrupted run resumes idempotently without
// duplicating or corrupting work.
func (o *Orchestrator) Execute(ctx context.Context) (*Result, error) {
	// Resolve the target home directory, create it, and load the snapshot.
	canonHome, err := CanonicalizeHomeDir(o.opts.HomeDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(canonHome, 0o700); err != nil {
		return nil, errors.Wrap(err, "create target home directory")
	}
	snap, err := o.source.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if snap == nil {
		return nil, ErrSnapshotRequired
	}

	// Load or initialize the durable checkpoint file (outside ~/.spacewave/).
	cpPath, err := o.resolveCheckpointPath(canonHome)
	if err != nil {
		return nil, err
	}
	cp, err := o.loadOrInitCheckpoint(cpPath, canonHome, snap)
	if err != nil {
		return nil, err
	}
	if err := cp.Save(cpPath, o.now()); err != nil {
		return nil, err
	}

	// Collect hardware-key follow-up actions once for the final summary.
	_, hardwareActions, err := o.source.ListSecrets(ctx)
	if err != nil {
		return nil, err
	}

	// Execute the 6 ordered stages, skipping stages already finished in cp.
	stages := AllStages()
	summaries := make([]StageSummary, 0, len(stages))
	for _, stage := range stages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if cp.IsStageDone(stage) {
			st := cp.Stage(stage)
			summaries = append(summaries, StageSummary{
				Stage:           stage,
				Status:          st.Status,
				SkippedByResume: true,
				Warnings:        slices.Clone(st.Warnings),
				WaitingSpaces:   slices.Clone(st.WaitingSpaces),
				DisplacedFiles:  slices.Clone(st.DisplacedFiles),
			})
			continue
		}

		// Dispatch one stage and persist its updated checkpoint immediately.
		summary, stageErr := o.runStage(ctx, stage, canonHome, cpPath, cp, snap)
		if stageErr != nil {
			cp.Stage(stage).Error = stageErr.Error()
			_ = cp.Save(cpPath, o.now())
			return nil, errors.Wrapf(stageErr, "restore stage %s", StageTitle(stage))
		}
		cp.Stage(stage).Error = ""
		if err := cp.Save(cpPath, o.now()); err != nil {
			return nil, err
		}
		summaries = append(summaries, summary)

		// Invoke optional post-stage hook (for progress reporting or interruption tests).
		if o.opts.AfterStage != nil {
			if err := o.opts.AfterStage(stage); err != nil {
				return nil, err
			}
		}
	}

	// Compute the final MacBackupJourney.tla outcome and persist it.
	var displaced []DisplacedFile
	var waiting []WaitingSpaceFolder
	var warnings []string
	for _, s := range summaries {
		displaced = append(displaced, s.DisplacedFiles...)
		waiting = append(waiting, s.WaitingSpaces...)
		warnings = append(warnings, s.Warnings...)
	}
	outcome := OutcomeRestored
	if len(waiting) > 0 || cp.Stage(StageCrossSpaceAndGit).Status == StageStatusPartial {
		outcome = OutcomePartiallyRestored
	}
	cp.Outcome = outcome
	if err := cp.Save(cpPath, o.now()); err != nil {
		return nil, err
	}

	// Assemble manual follow-up actions (hardware keys and waiting closed Spaces).
	manualActions := slices.Clone(hardwareActions)
	for _, w := range waiting {
		manualActions = append(manualActions, ManualAction{
			Category: "closed_space",
			Item:     w.Path + " (Space " + w.SpaceID + ")",
			Detail:   w.Reason + "; rerun restore once access reopens",
		})
	}
	return &Result{
		Outcome:            outcome,
		SnapshotID:         snap.GetSnapshotId(),
		BackupSpaceID:      o.source.BackupSpaceID(),
		MachineName:        snap.GetMachineName(),
		HomeDir:            canonHome,
		CheckpointPath:     cpPath,
		DisplacedBackupDir: cp.DisplacedBackupDir,
		Stages:             summaries,
		DisplacedFiles:     displaced,
		WaitingSpaces:      waiting,
		ManualActions:      manualActions,
		Warnings:           warnings,
		LostDeviceKey:      strings.TrimSpace(o.opts.LostDeviceKey),
	}, nil
}

// runStage dispatches one numbered restore stage.
func (o *Orchestrator) runStage(
	ctx context.Context,
	stage StageID,
	canonHome string,
	cpPath string,
	cp *Checkpoint,
	snap *s4wave_backup.BackupSnapshot,
) (StageSummary, error) {
	switch stage {
	case StageAppsAndToolchains:
		return o.runAppsAndToolchains(ctx, cp)
	case StageKeysAndSecrets:
		return o.runKeysAndSecrets(ctx, canonHome, cpPath, cp)
	case StageDotfiles:
		return o.runDotfiles(ctx, canonHome, cpPath, cp, snap)
	case StagePickedSettings:
		return o.runPickedSettings(ctx, canonHome, cp)
	case StagePersonalFiles:
		return o.runPersonalFiles(ctx, canonHome, cpPath, cp, snap)
	case StageCrossSpaceAndGit:
		return o.runCrossSpaceAndGit(ctx, canonHome, cpPath, cp, snap)
	default:
		return StageSummary{}, errors.Errorf("unknown restore stage %q", stage)
	}
}

// runAppsAndToolchains executes Stage 1: Homebrew Brewfile and language toolchains.
func (o *Orchestrator) runAppsAndToolchains(ctx context.Context, cp *Checkpoint) (StageSummary, error) {
	// Gracefully no-op with a warning on non-macOS hosts.
	st := cp.Stage(StageAppsAndToolchains)
	st.Warnings = nil
	if o.hostOS != "darwin" {
		st.Warnings = append(st.Warnings, "skipping macOS apps and toolchains restore on "+o.hostOS)
		st.Status = StageStatusCompleted
		return StageSummary{
			Stage:    StageAppsAndToolchains,
			Status:   st.Status,
			Warnings: slices.Clone(st.Warnings),
		}, nil
	}

	// Restore Homebrew Brewfile entries when captured and not skipped.
	restoredCount := 0
	if !o.opts.SkipApps {
		rawBrew, ok, err := o.source.ReadBrewfile(ctx)
		if err != nil {
			return StageSummary{}, err
		}
		if ok {
			bundle, err := backup_macos_brew.NewBundle(o.runner)
			if err != nil {
				return StageSummary{}, err
			}
			res, err := bundle.Restore(ctx, rawBrew, backup_macos_brew.RestoreOptions{})
			if err != nil {
				return StageSummary{}, err
			}
			restoredCount += res.PlannedCount
			for _, w := range res.Warnings {
				st.Warnings = append(st.Warnings, formatMacWarning(w))
			}
		}
	}

	// Restore language toolchains when captured and not skipped.
	if !o.opts.SkipToolchains {
		manifest, ok, err := o.source.ReadToolchainManifest(ctx)
		if err != nil {
			return StageSummary{}, err
		}
		if ok && manifest != nil {
			tc, err := backup_macos_toolchain.NewToolchains(o.runner)
			if err != nil {
				return StageSummary{}, err
			}
			res, err := tc.Restore(ctx, manifest, backup_macos_toolchain.RestoreOptions{})
			if err != nil {
				return StageSummary{}, err
			}
			restoredCount += res.ExecutedCount
			for _, w := range res.Warnings {
				st.Warnings = append(st.Warnings, formatMacWarning(w))
			}
		}
	}

	// Mark Stage 1 complete and return its summary.
	st.Status = StageStatusCompleted
	return StageSummary{
		Stage:         StageAppsAndToolchains,
		Status:        st.Status,
		RestoredCount: restoredCount,
		Warnings:      slices.Clone(st.Warnings),
	}, nil
}

// runKeysAndSecrets executes Stage 2: portable sealed secrets with strict 0600
// permissions and immediate memory scrubbing.
func (o *Orchestrator) runKeysAndSecrets(
	ctx context.Context,
	canonHome string,
	cpPath string,
	cp *Checkpoint,
) (StageSummary, error) {
	// Enumerate portable secret metadata without logging or checkpointing payloads.
	st := cp.Stage(StageKeysAndSecrets)
	items, _, err := o.source.ListSecrets(ctx)
	if err != nil {
		return StageSummary{}, err
	}

	// Restore each incomplete secret with strict 0600 permissions and scrub immediately.
	restoredCount := 0
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return StageSummary{}, err
		}
		if cp.IsItemCompleted(StageKeysAndSecrets, item.ObjectKey) {
			continue
		}
		relDest, err := DefaultSecretDestRelPath(item, o.opts.SecretDestinations)
		if err != nil {
			return StageSummary{}, err
		}
		destPath, err := ConfinedHomePath(canonHome, relDest, false)
		if err != nil {
			return StageSummary{}, err
		}

		// Write the secret aside, then swap it with any existing file. Until then
		// the existing file, which may be the key in use, stays in place.
		displaced, err := stageAndInstall(destPath, cp.DisplacedBackupDir, relDest, func(stagePath string) error {
			return o.writeOneSecret(ctx, item.ObjectKey, stagePath)
		})
		if displaced != nil {
			st.DisplacedFiles = append(st.DisplacedFiles, *displaced)
		}
		if err != nil {
			return StageSummary{}, err
		}
		cp.MarkItemCompleted(StageKeysAndSecrets, item.ObjectKey)
		if err := cp.Save(cpPath, o.now()); err != nil {
			return StageSummary{}, err
		}
		restoredCount++
	}

	// Mark Stage 2 complete after every portable secret is written cleanly.
	st.Status = StageStatusCompleted
	return StageSummary{
		Stage:          StageKeysAndSecrets,
		Status:         st.Status,
		RestoredCount:  restoredCount,
		Warnings:       slices.Clone(st.Warnings),
		DisplacedFiles: slices.Clone(st.DisplacedFiles),
	}, nil
}

// writeOneSecret reads one secret payload, writes it atomically with 0600
// permissions, and scrubs the plaintext buffer before returning.
func (o *Orchestrator) writeOneSecret(ctx context.Context, objectKey, destPath string) error {
	// Read the plaintext secret and schedule unconditional scrubbing.
	payload, err := o.source.ReadSecret(ctx, objectKey)
	if err != nil {
		return errors.Wrapf(err, "read secret %q", objectKey)
	}
	defer scrub.Scrub(payload)

	// Write atomically to a 0600 temporary file inside a 0700 parent directory.
	parent := filepath.Dir(destPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return errors.Wrapf(err, "create secret directory for %q", objectKey)
	}
	f, err := os.CreateTemp(parent, ".spacewave-secret-*")
	if err != nil {
		return errors.Wrapf(err, "create temp secret file for %q", objectKey)
	}
	tmpPath := f.Name()
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return errors.Wrapf(err, "write secret %q", objectKey)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return errors.Wrapf(err, "sync secret %q", objectKey)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrapf(err, "close secret %q", objectKey)
	}

	// Enforce strict 0600 permissions and atomically move into place.
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrapf(err, "chmod 0600 secret %q", objectKey)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrapf(err, "install secret %q", objectKey)
	}
	return nil
}

// runDotfiles executes Stage 3: dotfiles restore with timestamped backup of any
// displaced existing files so nothing is ever silently overwritten.
func (o *Orchestrator) runDotfiles(
	ctx context.Context,
	canonHome string,
	cpPath string,
	cp *Checkpoint,
	snap *s4wave_backup.BackupSnapshot,
) (StageSummary, error) {
	// Collect and sort all dotfile CapturedFolders for deterministic restore.
	st := cp.Stage(StageDotfiles)
	var dotfiles []*s4wave_backup.CapturedFolder
	for _, cf := range snap.GetCapturedFolders() {
		if cf.GetDisposition() == s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES {
			dotfiles = append(dotfiles, cf)
		}
	}
	slices.SortFunc(dotfiles, func(a, b *s4wave_backup.CapturedFolder) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})

	// Restore each incomplete dotfile, moving any existing file to DisplacedBackupDir first.
	restoredCount := 0
	for _, cf := range dotfiles {
		// Validate context, resume progress, and home-directory confinement.
		if err := ctx.Err(); err != nil {
			return StageSummary{}, err
		}
		cleanRel, err := CleanHomeRelPath(cf.GetPath())
		if err != nil {
			return StageSummary{}, err
		}
		if cp.IsItemCompleted(StageDotfiles, cleanRel) {
			continue
		}
		destPath, err := ConfinedHomePath(canonHome, cleanRel, true)
		if err != nil {
			return StageSummary{}, err
		}

		// Extract the dotfile or dotfile directory aside from the backup UnixFS
		// tree, then swap it with any existing one, so a failed or interrupted
		// extraction leaves the existing one in place.
		displaced, err := stageAndInstall(destPath, cp.DisplacedBackupDir, cleanRel, func(stagePath string) error {
			return o.source.RestoreUnixFS(ctx, cf.GetUnixfsObjectKey(), cf.GetUnixfsSubpath(), stagePath)
		})
		if displaced != nil {
			st.DisplacedFiles = append(st.DisplacedFiles, *displaced)
		}
		if err != nil {
			return StageSummary{}, errors.Wrapf(err, "restore dotfile %q", cleanRel)
		}
		cp.MarkItemCompleted(StageDotfiles, cleanRel)
		if err := cp.Save(cpPath, o.now()); err != nil {
			return StageSummary{}, err
		}
		restoredCount++
	}

	// Mark Stage 3 complete and return displaced-file records.
	st.Status = StageStatusCompleted
	return StageSummary{
		Stage:          StageDotfiles,
		Status:         st.Status,
		RestoredCount:  restoredCount,
		Warnings:       slices.Clone(st.Warnings),
		DisplacedFiles: slices.Clone(st.DisplacedFiles),
	}, nil
}

// runPickedSettings executes Stage 4: cfprefsd-safe defaults import and
// LaunchAgent restoration with zero symlinks.
func (o *Orchestrator) runPickedSettings(
	ctx context.Context,
	canonHome string,
	cp *Checkpoint,
) (StageSummary, error) {
	// Gracefully no-op with a warning on non-macOS hosts.
	st := cp.Stage(StagePickedSettings)
	st.Warnings = nil
	if o.hostOS != "darwin" {
		st.Warnings = append(st.Warnings, "skipping macOS preferences and LaunchAgents restore on "+o.hostOS)
		st.Status = StageStatusCompleted
		return StageSummary{
			Stage:    StagePickedSettings,
			Status:   st.Status,
			Warnings: slices.Clone(st.Warnings),
		}, nil
	}

	// Import user-picked preference domains through cfprefsd-safe defaults import.
	restoredCount := 0

	// Collect Stage 4 preference domain and LaunchAgent counts.
	domains, err := o.source.ReadPreferences(ctx)
	if err != nil {
		return StageSummary{}, err
	}
	if len(domains) > 0 {
		prefs, err := backup_macos_preferences.NewPreferences(o.runner)
		if err != nil {
			return StageSummary{}, err
		}
		selected := o.selectPreferenceDomains(domains)
		res, err := prefs.Restore(ctx, domains, backup_macos_preferences.RestoreOptions{
			HomeDir:          canonHome,
			Selected:         selected,
			SkipRunningApps:  o.opts.SkipRunningApps,
			SkipRunningCheck: o.opts.SkipRunningCheck,
			FailOnSymlink:    true,
		})
		if err != nil {
			return StageSummary{}, err
		}
		restoredCount += len(res.ImportedKeys)
		for _, w := range res.Warnings {
			st.Warnings = append(st.Warnings, formatMacWarning(w))
		}
	}

	// Restore user-authored LaunchAgents when captured and not skipped.
	if !o.opts.SkipLaunchAgents {
		agents, err := o.source.ReadLaunchAgents(ctx)
		if err != nil {
			return StageSummary{}, err
		}
		if len(agents) > 0 {
			la, err := backup_macos_launchagent.NewLaunchAgents(o.runner)
			if err != nil {
				return StageSummary{}, err
			}
			res, err := la.Restore(ctx, agents, backup_macos_launchagent.RestoreOptions{
				HomeDir:       canonHome,
				SkipBootstrap: o.opts.SkipLaunchAgentBootstrap,
				FailOnSymlink: true,
			})
			if err != nil {
				return StageSummary{}, err
			}
			restoredCount += res.WrittenCount
			for _, w := range res.Warnings {
				st.Warnings = append(st.Warnings, formatMacWarning(w))
			}
		}
	}

	// Mark Stage 4 complete and return its summary.
	st.Status = StageStatusCompleted
	return StageSummary{
		Stage:         StagePickedSettings,
		Status:        st.Status,
		RestoredCount: restoredCount,
		Warnings:      slices.Clone(st.Warnings),
	}, nil
}

// runPersonalFiles executes Stage 5: personal folders with symlinks, perms,
// and non-ephemeral extended attributes.
func (o *Orchestrator) runPersonalFiles(
	ctx context.Context,
	canonHome string,
	cpPath string,
	cp *Checkpoint,
	snap *s4wave_backup.BackupSnapshot,
) (StageSummary, error) {
	// Collect and sort all PERSONAL_FILES CapturedFolders.
	st := cp.Stage(StagePersonalFiles)
	var folders []*s4wave_backup.CapturedFolder
	for _, cf := range snap.GetCapturedFolders() {
		if cf.GetDisposition() == s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES {
			folders = append(folders, cf)
		}
	}
	slices.SortFunc(folders, func(a, b *s4wave_backup.CapturedFolder) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})

	// Restore each incomplete personal folder confined strictly within canonHome.
	restoredCount := 0
	for _, cf := range folders {
		if err := ctx.Err(); err != nil {
			return StageSummary{}, err
		}
		cleanRel, err := CleanHomeRelPath(cf.GetPath())
		if err != nil {
			return StageSummary{}, err
		}
		if cp.IsItemCompleted(StagePersonalFiles, cleanRel) {
			continue
		}
		destPath, err := ConfinedHomePath(canonHome, cleanRel, false)
		if err != nil {
			return StageSummary{}, err
		}
		if err := o.source.RestoreUnixFS(ctx, cf.GetUnixfsObjectKey(), cf.GetUnixfsSubpath(), destPath); err != nil {
			return StageSummary{}, errors.Wrapf(err, "restore personal folder %q", cleanRel)
		}
		cp.MarkItemCompleted(StagePersonalFiles, cleanRel)
		if err := cp.Save(cpPath, o.now()); err != nil {
			return StageSummary{}, err
		}
		restoredCount++
	}

	// Mark Stage 5 complete.
	st.Status = StageStatusCompleted
	return StageSummary{
		Stage:         StagePersonalFiles,
		Status:        st.Status,
		RestoredCount: restoredCount,
		Warnings:      slices.Clone(st.Warnings),
	}, nil
}

// runCrossSpaceAndGit executes Stage 6: delegated CrossSpaceRef folders
// (gracefully recording any closed owning Space without aborting) and
// standalone Git checkouts.
func (o *Orchestrator) runCrossSpaceAndGit(
	ctx context.Context,
	canonHome string,
	cpPath string,
	cp *Checkpoint,
	snap *s4wave_backup.BackupSnapshot,
) (StageSummary, error) {
	// Reset WaitingSpaces for this pass so Spaces that reopened clear cleanly.
	st := cp.Stage(StageCrossSpaceAndGit)
	st.WaitingSpaces = nil
	restoredCount := 0

	// Restore delegated CrossSpaceRef folders; closed Spaces wait instead of aborting.
	delegated := slices.Clone(snap.GetDelegatedFolders())
	slices.SortFunc(delegated, func(a, b *s4wave_backup.DelegatedFolder) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	for _, df := range delegated {
		if err := ctx.Err(); err != nil {
			return StageSummary{}, err
		}
		cleanRel, err := CleanHomeRelPath(df.GetPath())
		if err != nil {
			return StageSummary{}, err
		}
		itemKey := "space:" + cleanRel
		if cp.IsItemCompleted(StageCrossSpaceAndGit, itemKey) {
			continue
		}
		destPath, err := ConfinedHomePath(canonHome, cleanRel, false)
		if err != nil {
			return StageSummary{}, err
		}
		if o.opts.CrossSpace == nil {
			st.WaitingSpaces = append(st.WaitingSpaces, WaitingSpaceFolder{
				Path:      cleanRel,
				SpaceID:   df.GetRef().GetSpaceId(),
				ObjectKey: df.GetRef().GetObjectKey(),
				Reason:    "no Session connected to access owning Space",
			})
			continue
		}
		displaced, err := stageAndInstall(destPath, cp.DisplacedBackupDir, cleanRel, func(stagePath string) error {
			return o.opts.CrossSpace.RestoreCrossSpace(ctx, df.GetRef(), stagePath, df.GetGitBranch())
		})
		if displaced != nil {
			st.DisplacedFiles = append(st.DisplacedFiles, *displaced)
		}
		if err != nil {
			if errors.Is(err, ErrSpaceClosed) {
				st.WaitingSpaces = append(st.WaitingSpaces, WaitingSpaceFolder{
					Path:      cleanRel,
					SpaceID:   df.GetRef().GetSpaceId(),
					ObjectKey: df.GetRef().GetObjectKey(),
					Reason:    err.Error(),
				})
				continue
			}
			return StageSummary{}, errors.Wrapf(err, "restore cross-Space folder %q", cleanRel)
		}
		cp.MarkItemCompleted(StageCrossSpaceAndGit, itemKey)
		if err := cp.Save(cpPath, o.now()); err != nil {
			return StageSummary{}, err
		}
		restoredCount++
	}

	// Clone standalone Git checkouts (superprojects before submodules).
	failedGit := 0
	checkouts := slices.Clone(snap.GetGitCheckouts())
	slices.SortFunc(checkouts, func(a, b *s4wave_backup.GitCheckoutRecord) int {
		if a.GetIsSubmodule() != b.GetIsSubmodule() {
			if !a.GetIsSubmodule() {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	for _, gc := range checkouts {
		if err := ctx.Err(); err != nil {
			return StageSummary{}, err
		}
		cleanRel, err := CleanHomeRelPath(gc.GetPath())
		if err != nil {
			return StageSummary{}, err
		}
		itemKey := "git:" + cleanRel
		if cp.IsItemCompleted(StageCrossSpaceAndGit, itemKey) {
			continue
		}
		destPath, err := ConfinedHomePath(canonHome, cleanRel, false)
		if err != nil {
			return StageSummary{}, err
		}
		displaced, err := stageAndInstall(destPath, cp.DisplacedBackupDir, cleanRel, func(stagePath string) error {
			return o.gitCloner.CloneCheckout(ctx, gc, stagePath)
		})
		if displaced != nil {
			st.DisplacedFiles = append(st.DisplacedFiles, *displaced)
		}
		if err != nil {
			failedGit++
			st.Warnings = append(st.Warnings, "git checkout "+cleanRel+": "+err.Error())
			continue
		}
		cp.MarkItemCompleted(StageCrossSpaceAndGit, itemKey)
		if err := cp.Save(cpPath, o.now()); err != nil {
			return StageSummary{}, err
		}
		restoredCount++
	}

	// Mark Stage 6 partial when closed Spaces wait or a Git clone failed, else completed.
	if len(st.WaitingSpaces) > 0 || failedGit > 0 {
		st.Status = StageStatusPartial
	} else {
		st.Status = StageStatusCompleted
	}
	return StageSummary{
		Stage:          StageCrossSpaceAndGit,
		Status:         st.Status,
		RestoredCount:  restoredCount,
		Warnings:       slices.Clone(st.Warnings),
		WaitingSpaces:  slices.Clone(st.WaitingSpaces),
		DisplacedFiles: slices.Clone(st.DisplacedFiles),
	}, nil
}

// resolveCheckpointPath returns the checkpoint file path outside ~/.spacewave/.
func (o *Orchestrator) resolveCheckpointPath(canonHome string) (string, error) {
	// Default to a hidden state file in canonHome outside ~/.spacewave/.
	p := strings.TrimSpace(o.opts.CheckpointPath)
	if p == "" {
		return filepath.Join(canonHome, DefaultCheckpointFilename), nil
	}
	resolvedPath, err := CanonicalizePath(p)
	if err != nil {
		return "", errors.Wrap(err, "resolve checkpoint path")
	}

	// Refuse any checkpoint targeting ~/.spacewave case-insensitively or via symlinks.
	if rel, relErr := filepath.Rel(canonHome, resolvedPath); relErr == nil {
		slashRel := filepath.ToSlash(rel)
		if slashRel != "." && slashRel != ".." && !strings.HasPrefix(slashRel, "../") {
			firstSeg, _, _ := strings.Cut(slashRel, "/")
			if strings.EqualFold(firstSeg, ".spacewave") {
				return "", errors.Wrapf(ErrForbiddenPath, "checkpoint path %q", p)
			}
		}
	}
	return resolvedPath, nil
}

// loadOrInitCheckpoint resumes an existing matching checkpoint or starts fresh.
func (o *Orchestrator) loadOrInitCheckpoint(
	cpPath string,
	canonHome string,
	snap *s4wave_backup.BackupSnapshot,
) (*Checkpoint, error) {
	// Load any existing checkpoint unless ResetCheckpoint was requested.
	if !o.opts.ResetCheckpoint {
		existing, err := LoadCheckpoint(cpPath)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			if existing.SnapshotID != snap.GetSnapshotId() {
				return nil, errors.Wrapf(
					ErrSnapshotMismatch,
					"checkpoint has snapshot %q, requested %q (use ResetCheckpoint to start fresh)",
					existing.SnapshotID,
					snap.GetSnapshotId(),
				)
			}
			if existing.DisplacedBackupDir == "" {
				existing.DisplacedBackupDir = o.defaultDisplacedDir(canonHome)
			}
			return existing, nil
		}
	}

	// Start a fresh checkpoint anchored to this snapshot and displaced backup directory.
	return NewCheckpoint(
		snap.GetSnapshotId(),
		o.source.BackupSpaceID(),
		snap.GetMachineId(),
		snap.GetMachineName(),
		canonHome,
		o.defaultDisplacedDir(canonHome),
		o.now(),
	), nil
}

// defaultDisplacedDir computes the timestamped displaced-dotfile backup dir.
func (o *Orchestrator) defaultDisplacedDir(canonHome string) string {
	ts := strings.TrimSpace(o.opts.DisplacedTimestamp)
	if ts == "" {
		ts = o.now().UTC().Format("20060102-150405")
	}
	return filepath.Join(canonHome, ".spacewave-restore-displaced", ts)
}

// selectPreferenceDomains returns the set of DomainKeys picked for Stage 4.
func (o *Orchestrator) selectPreferenceDomains(domains []backup_macos_preferences.Domain) map[backup_macos_preferences.DomainKey]bool {
	// Honor explicit caller selection when provided.
	if o.opts.PickedPreferenceDomains != nil {
		out := make(map[backup_macos_preferences.DomainKey]bool, len(o.opts.PickedPreferenceDomains))
		for _, d := range domains {
			if o.opts.PickedPreferenceDomains[d.Key()] {
				out[d.Key()] = true
			}
		}
		return out
	}

	// Otherwise select every domain marked DefaultSelected by the preferences adapter.
	out := make(map[backup_macos_preferences.DomainKey]bool, len(domains))
	for _, d := range domains {
		if d.DefaultSelected {
			out[d.Key()] = true
		}
	}
	return out
}

// displaceExistingPath moves srcPath into backupRoot/<cleanRel> without
// overwriting an existing backup entry.
func displaceExistingPath(srcPath, backupRoot, cleanRel string) (string, error) {
	// Ensure the backup parent directory exists with private 0700 permissions.
	dstPath := filepath.Join(backupRoot, filepath.FromSlash(cleanRel))
	if _, statErr := os.Lstat(dstPath); statErr == nil {
		for suffix := 1; ; suffix++ {
			candidate := dstPath + "." + strconv.Itoa(suffix)
			if _, err := os.Lstat(candidate); os.IsNotExist(err) {
				dstPath = candidate
				break
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return "", err
	}

	// Move atomically via os.Rename when on the same filesystem.
	if err := os.Rename(srcPath, dstPath); err == nil {
		return dstPath, nil
	}

	// Fall back to copy-and-remove when srcPath and dstPath span mounts.
	info, err := os.Lstat(srcPath)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(srcPath)
		if err != nil {
			return "", err
		}
		if err := os.Symlink(target, dstPath); err != nil {
			return "", err
		}
		if err := os.Remove(srcPath); err != nil {
			return "", err
		}
		return dstPath, nil
	}
	if info.IsDir() {
		return "", errors.Errorf("cannot move directory %q across filesystems to %q", srcPath, dstPath)
	}
	if err := copyFileContents(srcPath, dstPath, info.Mode().Perm()); err != nil {
		return "", err
	}
	if err := os.Remove(srcPath); err != nil {
		return "", err
	}
	return dstPath, nil
}

// copyFileContents copies one regular file from srcPath to dstPath preserving perm.
func copyFileContents(srcPath, dstPath string, perm os.FileMode) error {
	// Open source and destination files.
	in, err := os.Open(srcPath) //nolint:gosec // confined backup path.
	if err != nil {
		return err
	}
	defer in.Close()
	if perm == 0 {
		perm = 0o600
	}
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm) //nolint:gosec // confined backup path.
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// formatMacWarning turns a structured macOS adapter warning into one readable line.
func formatMacWarning(w backup_macos.Warning) string {
	if w.Item != "" {
		return "[" + string(w.Code) + "] " + w.Item + ": " + w.Detail
	}
	return "[" + string(w.Code) + "] " + w.Detail
}

// stageAndInstall runs populate on a path in a sibling staging directory,
// displaces any pre-existing file or directory at destPath into backupRoot only
// after populate succeeds, and atomically moves the staged output to destPath.
// A failed install moves the pre-existing path back. The returned record is set
// whenever the pre-existing path ends up in backupRoot, also beside an error.
func stageAndInstall(
	destPath string,
	backupRoot string,
	cleanRel string,
	populate func(stagePath string) error,
) (*DisplacedFile, error) {
	// Create a sibling staging container and always clean it up on exit.
	parent := filepath.Dir(destPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, errors.Wrapf(err, "create parent directory for %q", cleanRel)
	}
	stageParent, err := os.MkdirTemp(parent, ".spacewave-stage-*")
	if err != nil {
		return nil, errors.Wrapf(err, "create staging directory for %q", cleanRel)
	}
	defer func() { _ = os.RemoveAll(stageParent) }()
	stagePath := filepath.Join(stageParent, "target")

	// Populate the staged path before touching any existing destPath.
	if err := populate(stagePath); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(stagePath); err != nil {
		return nil, errors.Wrapf(err, "stat staged %q", cleanRel)
	}

	// Back up any pre-existing path at destPath before atomic rename.
	var displaced *DisplacedFile
	if _, statErr := os.Lstat(destPath); statErr == nil {
		backupPath, err := displaceExistingPath(destPath, backupRoot, cleanRel)
		if err != nil {
			return nil, errors.Wrapf(err, "backup displaced path %q", cleanRel)
		}
		displaced = &DisplacedFile{
			OriginalRelPath: cleanRel,
			BackupPath:      backupPath,
		}
	} else if !os.IsNotExist(statErr) {
		return nil, errors.Wrapf(statErr, "stat destination %q", cleanRel)
	}

	// Atomically move the completed staged path to destPath, or put the
	// displaced one back.
	if err := os.Rename(stagePath, destPath); err != nil {
		if displaced != nil && os.Rename(displaced.BackupPath, destPath) == nil {
			displaced = nil
		}
		return displaced, errors.Wrapf(err, "install %q", cleanRel)
	}
	return displaced, nil
}
