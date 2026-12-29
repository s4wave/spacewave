//go:build !js

package spacewave_cli

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	backup_macos_preferences "github.com/s4wave/spacewave/core/backup/macos/preferences"
	backup_restore "github.com/s4wave/spacewave/core/backup/restore"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	"github.com/s4wave/spacewave/db/world"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/sirupsen/logrus"
)

// backupRestoreArgs holds the flags and runtime seams for spacewave backup restore.
type backupRestoreArgs struct {
	// statePath selects the daemon state directory.
	statePath string
	// sessionIdx selects the signed-in operator Session.
	sessionIdx uint
	// spaceID selects the Personal Backup Space by ID or name.
	spaceID string
	// snapshotID optionally selects a specific BackupSnapshot ID instead of the newest.
	snapshotID string
	// targetHome is the destination home directory (defaults to os.UserHomeDir).
	targetHome string
	// stateFile overrides the resumable checkpoint file path.
	stateFile string
	// resetState discards any existing restore checkpoint before running.
	resetState bool
	// dryRun prints the one-page preflight checklist and exits without writing.
	dryRun bool
	// yes skips the interactive preflight confirmation prompt.
	yes bool
	// skipApps skips Homebrew Brewfile installation in Stage 1.
	skipApps bool
	// skipToolchains skips language toolchain installation in Stage 1.
	skipToolchains bool
	// skipLaunchAgents skips ~/Library/LaunchAgents restoration in Stage 4.
	skipLaunchAgents bool
	// pickDomains restricts Stage 4 macOS preferences import to explicitly named domains.
	pickDomains cli.StringSlice
	// lostDeviceKey identifies the lost Device to offer retiring at the end of restore.
	lostDeviceKey string
	// retireLostDevice retires lostDeviceKey after restore when combined with --yes.
	retireLostDevice bool

	// identity optionally selects a PEM key or "password" for cold-start off-Mac restore.
	identity string
	// prefix optionally overrides the off-Mac backup key prefix.
	prefix string
	// gdriveFolderID selects a Google Drive folder for cold-start off-Mac restore.
	gdriveFolderID string
	// s3Bucket selects an S3 bucket for cold-start off-Mac restore.
	s3Bucket string
	// s3Endpoint selects an S3 endpoint hostname.
	s3Endpoint string
	// s3Region selects an S3 signing region.
	s3Region string
	// s3Insecure allows plain HTTP to the S3 endpoint.
	s3Insecure bool

	// in reads interactive user confirmations (defaults to os.Stdin).
	in io.Reader
	// out writes the preflight checklist, progress, and final summary (defaults to os.Stdout).
	out io.Writer
	// openRuntime optionally overrides Session/MountedBackup connection in tests.
	openRuntime func(ctx context.Context, c *cli.Context) (*backupRestoreRuntime, error)
}

// newBackupRestoreCommand builds the spacewave backup restore subcommand.
func newBackupRestoreCommand() *cli.Command {
	args := &backupRestoreArgs{
		in:  os.Stdin,
		out: os.Stdout,
	}
	return args.command()
}

// command constructs the cli.Command bound to a.
func (a *backupRestoreArgs) command() *cli.Command {
	return &cli.Command{
		Name:  "restore",
		Usage: "restore a Mac snapshot in 6 resumable stages under your Session",
		Description: "Prints a one-page preflight checklist before writing anything, then executes\n" +
			"6 idempotent resumable stages: (1) apps & toolchains, (2) keys & secrets (0600),\n" +
			"(3) dotfiles with displaced-file backup, (4) picked settings, (5) personal files,\n" +
			"and (6) cross-Space & Git checkouts. Closed owning Spaces wait without blocking\n" +
			"your other files, and lost-Device retirement is offered only after restore completes.",
		Flags:  a.BuildFlags(),
		Action: a.Run,
	}
}

// BuildFlags returns all flags accepted by spacewave backup restore.
func (a *backupRestoreArgs) BuildFlags() []cli.Flag {
	return append(
		clientFlags(&a.statePath, &a.sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "Personal Backup Space ID or name",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &a.spaceID,
		},
		&cli.StringFlag{
			Name:        "snapshot",
			Usage:       "BackupSnapshot ID to restore (default: newest)",
			Destination: &a.snapshotID,
		},
		&cli.StringFlag{
			Name:        "target-home",
			Usage:       "destination home directory (default: current user home)",
			Destination: &a.targetHome,
		},
		&cli.StringFlag{
			Name:        "state-file",
			Usage:       "resumable checkpoint JSON path (default: <target-home>/.spacewave-restore-state.json)",
			Destination: &a.stateFile,
		},
		&cli.BoolFlag{
			Name:        "reset-state",
			Usage:       "discard any existing restore checkpoint and start fresh",
			Destination: &a.resetState,
		},
		&cli.BoolFlag{
			Name:        "dry-run",
			Usage:       "show the one-page preflight checklist and exit without writing",
			Destination: &a.dryRun,
		},
		&cli.BoolFlag{
			Name:        "yes",
			Usage:       "approve the preflight checklist without prompting",
			Destination: &a.yes,
		},
		&cli.BoolFlag{
			Name:        "skip-apps",
			Usage:       "skip Homebrew Brewfile installation in Stage 1",
			Destination: &a.skipApps,
		},
		&cli.BoolFlag{
			Name:        "skip-toolchains",
			Usage:       "skip language toolchain installation in Stage 1",
			Destination: &a.skipToolchains,
		},
		&cli.BoolFlag{
			Name:        "skip-launch-agents",
			Usage:       "skip ~/Library/LaunchAgents restoration in Stage 4",
			Destination: &a.skipLaunchAgents,
		},
		&cli.StringSliceFlag{
			Name:        "pick-domain",
			Usage:       "macOS preference domain to import in Stage 4 (repeatable)",
			Destination: &a.pickDomains,
		},
		&cli.StringFlag{
			Name:        "lost-device",
			Usage:       "lost Device object key to offer retiring after restore finishes",
			Destination: &a.lostDeviceKey,
		},
		&cli.BoolFlag{
			Name:        "retire-lost-device",
			Usage:       "retire --lost-device after restore completes (requires --yes or prompt approval)",
			Destination: &a.retireLostDevice,
		},
		&cli.StringFlag{
			Name:        "identity",
			Category:    "Off-Mac Cold Start",
			Usage:       "PEM entity key file or \"password\" for cold-start restore from Drive/S3",
			Destination: &a.identity,
		},
		&cli.StringFlag{
			Name:        "prefix",
			Category:    "Off-Mac Cold Start",
			Usage:       "off-Mac backup key prefix instead of space-backups/<space>/",
			Destination: &a.prefix,
		},
		&cli.StringFlag{
			Name:        "gdrive-folder-id",
			Category:    "Off-Mac Cold Start",
			Usage:       "Google Drive folder ID holding off-Mac backups",
			Destination: &a.gdriveFolderID,
		},
		&cli.StringFlag{
			Name:        "s3-bucket",
			Category:    "Off-Mac Cold Start",
			Usage:       "S3 bucket holding off-Mac backups",
			Destination: &a.s3Bucket,
		},
		&cli.StringFlag{
			Name:        "s3-endpoint",
			Category:    "Off-Mac Cold Start",
			Usage:       "S3 endpoint hostname",
			Destination: &a.s3Endpoint,
		},
		&cli.StringFlag{
			Name:        "s3-region",
			Category:    "Off-Mac Cold Start",
			Usage:       "S3 signing region",
			Destination: &a.s3Region,
		},
		&cli.BoolFlag{
			Name:        "s3-insecure",
			Category:    "Off-Mac Cold Start",
			Usage:       "connect to the S3 endpoint without TLS",
			Destination: &a.s3Insecure,
		},
	)
}

// Run prints the preflight checklist, awaits confirmation unless --yes or
// --dry-run is set, executes the 6 resumable stages, and offers lost-Device
// retirement at the end.
func (a *backupRestoreArgs) Run(c *cli.Context) error {
	// Resolve target home directory and I/O streams.
	ctx := c.Context
	out := a.out
	if out == nil {
		out = c.App.Writer
	}
	in := a.in
	if in == nil {
		in = os.Stdin
	}

	// Expand leading tildes on target-home and state-file paths.
	targetHome, err := expandHomeTilde(strings.TrimSpace(a.targetHome))
	if err != nil {
		return errors.Wrap(err, "resolve target home directory")
	}
	if targetHome == "" {
		targetHome, err = os.UserHomeDir()
		if err != nil {
			return errors.Wrap(err, "resolve user home directory")
		}
	}
	stateFile, err := expandHomeTilde(strings.TrimSpace(a.stateFile))
	if err != nil {
		return errors.Wrap(err, "resolve state file path")
	}

	// Open the backup source, cross-Space restorer, and Device retirer.
	opener := a.openRuntime
	if opener == nil {
		opener = a.openDefaultRuntime
	}
	rt, err := opener(ctx, c)
	if err != nil {
		return err
	}
	if rt.release != nil {
		defer rt.release()
	}

	// Build the restore Orchestrator and run read-only preflight first.
	opts := backup_restore.Options{
		HomeDir:                 targetHome,
		CheckpointPath:          stateFile,
		ResetCheckpoint:         a.resetState,
		HostOS:                  rt.hostOS,
		SkipApps:                a.skipApps,
		SkipToolchains:          a.skipToolchains,
		PickedPreferenceDomains: parsePickedDomains(a.pickDomains.Value()),
		SkipLaunchAgents:        a.skipLaunchAgents,
		LostDeviceKey:           strings.TrimSpace(a.lostDeviceKey),
		CommandRunner:           rt.runner,
		CrossSpace:              rt.crossSpace,
		AfterStage:              rt.afterStage,
	}
	orch, err := backup_restore.NewOrchestrator(rt.source, opts)
	if err != nil {
		return err
	}
	report, err := orch.Preflight(ctx)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(out, backup_restore.FormatPreflight(report)+"\n"); err != nil {
		return err
	}

	// Stop immediately on --dry-run without writing a single byte.
	if a.dryRun {
		_, err := io.WriteString(out, "Dry run: no files were written.\n")
		return err
	}

	// Enforce MacBackupJourney.tla WritesNeedApproval before writing anything.
	reader := bufio.NewReader(in)
	if !a.yes {
		approved, err := promptYesNo(reader, out, "Proceed with restore? [y/N]: ")
		if err != nil {
			return err
		}
		if !approved {
			_, err := io.WriteString(out, "Restore cancelled; no files were written.\n")
			return err
		}
	}

	// Execute all 6 resumable stages and print the outcome summary.
	res, err := orch.Execute(ctx)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(out, backup_restore.FormatResult(res)+"\n"); err != nil {
		return err
	}

	// Offer lost-Device retirement at the end without ever auto-deleting.
	return a.handleLostDeviceRetirement(ctx, reader, out, rt.retirer, res)
}

// handleLostDeviceRetirement asks the user whether to retire the lost Device
// after restore finishes, only invoking RetireDevice on explicit confirmation.
func (a *backupRestoreArgs) handleLostDeviceRetirement(
	ctx context.Context,
	reader *bufio.Reader,
	out io.Writer,
	retirer backup_restore.DeviceRetirer,
	res *backup_restore.Result,
) error {
	// Skip when no lost Device key was supplied.
	lostKey := strings.TrimSpace(res.LostDeviceKey)
	if lostKey == "" {
		return nil
	}
	if retirer == nil {
		_, err := io.WriteString(
			out,
			"To retire the lost Device once signed in, run: spacewave device retire --space "+res.BackupSpaceID+" "+lostKey+"\n",
		)
		return err
	}

	// Confirm explicitly unless both --yes and --retire-lost-device were set.
	shouldRetire := a.yes && a.retireLostDevice
	if !shouldRetire {
		prompt := "Retire lost Device \"" + lostKey + "\" so it can no longer reach your Spaces? [y/N]: "
		var err error
		shouldRetire, err = promptYesNo(reader, out, prompt)
		if err != nil {
			return err
		}
	}
	if !shouldRetire {
		_, err := io.WriteString(
			out,
			"Lost Device left active. Retire later with: spacewave device retire --space "+res.BackupSpaceID+" "+lostKey+"\n",
		)
		return err
	}

	// Retire the lost Device under the operator's Session.
	if err := retirer.RetireDevice(ctx, res.BackupSpaceID, lostKey); err != nil {
		return errors.Wrapf(err, "retire lost Device %q", lostKey)
	}
	_, err := io.WriteString(out, "Lost Device retired ("+lostKey+")\n")
	return err
}

// openDefaultRuntime opens either a cold-start off-Mac MountedBackup (when
// --identity is set) or the operator's live daemon Session.
func (a *backupRestoreArgs) openDefaultRuntime(ctx context.Context, c *cli.Context) (*backupRestoreRuntime, error) {
	// Dispatch to cold-start off-Mac restore when --identity is supplied.
	if strings.TrimSpace(a.identity) != "" {
		return a.openColdStartRuntime(ctx)
	}
	return a.openSessionRuntime(ctx, c)
}

// openSessionRuntime mounts the Personal Backup Space under the operator's
// daemon Session and wires cross-Space World access and Device retirement.
func (a *backupRestoreArgs) openSessionRuntime(ctx context.Context, c *cli.Context) (*backupRestoreRuntime, error) {
	// Connect to the daemon and mount the selected operator Session.
	client, err := connectDaemonFromContext(ctx, c, a.statePath)
	if err != nil {
		return nil, err
	}
	sess, err := client.mountSession(ctx, sessionIndex32(a.sessionIdx))
	if err != nil {
		client.close()
		return nil, err
	}

	// Resolve and mount the Personal Backup Space and its World engine.
	backupSpaceID, err := client.resolveSpaceID(ctx, sess, a.spaceID)
	if err != nil {
		sess.Release()
		client.close()
		return nil, err
	}
	spaceSvc, releaseSpace, err := client.mountSpace(ctx, sess, backupSpaceID)
	if err != nil {
		sess.Release()
		client.close()
		return nil, err
	}
	engine, releaseEngine, err := client.accessWorldEngine(ctx, spaceSvc)
	if err != nil {
		releaseSpace()
		sess.Release()
		client.close()
		return nil, err
	}

	// Wire WorldSource with Session-authorized Secret payload reads.
	le := logrus.NewEntry(logrus.StandardLogger())
	src := backup_restore.NewWorldSource(backupSpaceID, a.snapshotID, engine, le)
	src.SetSecretReader(func(ctx context.Context, objectKey string) ([]byte, error) {
		resp, err := spaceSvc.ReadSecretPayload(ctx, &s4wave_space.ReadSecretPayloadRequest{
			ObjectKey: objectKey,
		})
		if err != nil {
			return nil, err
		}
		return resp.GetPayload().GetValue(), nil
	})

	// Wire cross-Space World opening under the same Session so closed Spaces degrade gracefully.
	crossSpace := backup_restore.NewWorldCrossSpaceRestorer(func(ctx context.Context, spaceID string) (world.Engine, func(), error) {
		return openSessionSpaceWorld(ctx, client, sess, spaceID)
	}, le)
	return &backupRestoreRuntime{
		source:     src,
		crossSpace: crossSpace,
		retirer:    &sessionDeviceRetirer{sess: sess},
		release: func() {
			releaseEngine()
			releaseSpace()
			sess.Release()
			client.close()
		},
	}, nil
}

// openColdStartRuntime mounts an off-Mac Phase 3 MountedBackup from Google
// Drive or S3 using the recovery phrase or PEM file.
func (a *backupRestoreArgs) openColdStartRuntime(ctx context.Context) (*backupRestoreRuntime, error) {
	// Reuse FsRestoreArgs location and identity unsealing helpers.
	fsArgs := &FsRestoreArgs{
		spaceID:        a.spaceID,
		prefix:         a.prefix,
		snapshot:       a.snapshotID,
		identity:       a.identity,
		gdriveFolderID: a.gdriveFolderID,
		s3Bucket:       a.s3Bucket,
		s3Endpoint:     a.s3Endpoint,
		s3Region:       a.s3Region,
		s3Insecure:     a.s3Insecure,
	}
	prefix, err := fsArgs.backupPrefix()
	if err != nil {
		return nil, err
	}
	unseal, err := fsArgs.readIdentity()
	if err != nil {
		return nil, err
	}
	objects, bucket, closeObjects, err := fsArgs.openLocation(ctx)
	if err != nil {
		return nil, err
	}

	// Mount the sealed off-Mac snapshot read-only over one shared PackStore.
	le := logrus.NewEntry(logrus.StandardLogger())
	mounted, err := space_backup_restore.Mount(ctx, le, objects, bucket, prefix, "", unseal)
	if err != nil {
		closeObjects()
		return nil, err
	}
	src := backup_restore.NewMountedBackupSource(a.spaceID, a.snapshotID, mounted, le)
	return &backupRestoreRuntime{
		source: src,
		release: func() {
			_ = mounted.Close()
			closeObjects()
		},
	}, nil
}

// openSessionSpaceWorld opens spaceID's World engine under sess, returning a
// cleanup func and wrapping access failures for graceful partial restore.
func openSessionSpaceWorld(
	ctx context.Context,
	client *sdkClient,
	sess *s4wave_session.Session,
	spaceID string,
) (world.Engine, func(), error) {
	// Mount the owning Space under the operator's Session.
	spaceSvc, releaseSpace, err := client.mountSpace(ctx, sess, spaceID)
	if err != nil {
		return nil, nil, err
	}
	eng, releaseEng, err := client.accessWorldEngine(ctx, spaceSvc)
	if err != nil {
		releaseSpace()
		return nil, nil, err
	}
	return eng, func() {
		releaseEng()
		releaseSpace()
	}, nil
}

// parsePickedDomains converts --pick-domain flag values into a DomainKey set.
func parsePickedDomains(raw []string) map[backup_macos_preferences.DomainKey]bool {
	// Return nil when no --pick-domain flags were passed so defaults apply.
	if len(raw) == 0 {
		return nil
	}
	out := make(map[backup_macos_preferences.DomainKey]bool, len(raw)*2)
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		out[backup_macos_preferences.DomainKey{
			Scope:  backup_macos_preferences.ScopePortable,
			Domain: trimmed,
		}] = true
		out[backup_macos_preferences.DomainKey{
			Scope:  backup_macos_preferences.ScopeByHost,
			Domain: trimmed,
		}] = true
	}
	return out
}

// promptYesNo writes prompt to out and reads one line from reader, returning
// true only for an explicit "y" or "yes" response.
func promptYesNo(reader *bufio.Reader, out io.Writer, prompt string) (bool, error) {
	// Display the confirmation prompt.
	if _, err := io.WriteString(out, prompt); err != nil {
		return false, err
	}

	// Read one line and default to false on EOF or blank input.
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

// expandHomeTilde expands a leading "~" or "~/" path prefix against the
// current user's home directory.
func expandHomeTilde(p string) (string, error) {
	// Return unchanged unless p begins with "~" or "~/".
	if p == "" || (p != "~" && !strings.HasPrefix(p, "~/")) {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if p == "~" {
		return home, nil
	}
	return filepath.Join(home, filepath.FromSlash(p[2:])), nil
}
