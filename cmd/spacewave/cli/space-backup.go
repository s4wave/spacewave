//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	s4wave_mount "github.com/s4wave/spacewave/sdk/mount"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// spaceBackupArgs holds the flags of the space backup commands.
type spaceBackupArgs struct {
	// statePath selects the connected daemon's state path.
	statePath *string
	// sessionIdx selects the mounted account Session.
	sessionIdx *uint
	// backend names the Google Drive backend of a new backup.
	backend string
	// backup selects one backup when a Space has several.
	backup string
}

// newSpaceBackupCommand builds the space backup add, run and status commands.
func newSpaceBackupCommand(statePath *string, sessionIdx *uint) *cli.Command {
	args := &spaceBackupArgs{statePath: statePath, sessionIdx: sessionIdx}
	backupFlag := &cli.StringFlag{Name: "backup", Usage: "backup ID, when the Space has several", Destination: &args.backup}
	return &cli.Command{
		Name:  "backup",
		Usage: "back up a Space's encrypted data to Google Drive from this device",
		Subcommands: []*cli.Command{
			{
				Name:      "add",
				Usage:     "add a backup of a Space to a Google Drive backend",
				ArgsUsage: "SPACE",
				Flags: []cli.Flag{&cli.StringFlag{
					Name: "backend", Required: true, Usage: "Google Drive backend name or ID", Destination: &args.backend,
				}},
				Action: args.add,
			},
			{
				Name:      "run",
				Usage:     "run a backup now and follow it until it finishes",
				ArgsUsage: "SPACE",
				Flags:     []cli.Flag{backupFlag},
				Action:    args.run,
			},
			{
				Name:      "status",
				Usage:     "show the backups on this device and their last results",
				ArgsUsage: "[SPACE]",
				Flags:     []cli.Flag{outputFlag()},
				Action:    args.status,
			},
		},
	}
}

// add saves a backup of a Space on the daemon's device.
func (a *spaceBackupArgs) add(c *cli.Context) error {
	// Check the arguments before connecting.
	if c.NArg() != 1 {
		return errors.New("name one Space")
	}

	// Save the backup through the daemon's Session.
	return withSession(c, *a.statePath, *a.sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
		return a.addBackup(ctx, sess, c.Args().First())
	})
}

// addBackup saves a backup of the named Space to the --backend backend.
func (a *spaceBackupArgs) addBackup(ctx context.Context, sess *s4wave_session.Session, space string) error {
	// Resolve the Space and the Google Drive backend.
	spaceID, err := s4wave_mount.ResolveSpaceID(ctx, sess, space)
	if err != nil {
		return err
	}
	backend, err := findStorageBackend(ctx, sess, a.backend)
	if err != nil {
		return err
	}
	if backend.GetGdrive().SizeVT() == 0 {
		return errors.New("choose a Google Drive backend")
	}

	// Save the backup and say how to run it.
	backup, err := sess.SetSpaceBackup(ctx, &account_settings.SpaceBackup{SpaceId: spaceID, StorageBackendId: backend.GetId()})
	if err != nil {
		return err
	}
	_, err = os.Stdout.WriteString("Added backup " + backup.GetId() + ". Run it with: spacewave space backup run " + space + "\n")
	return err
}

// run runs a backup and prints its states until the pass settles. It fails
// unless the backup ends up to date.
func (a *spaceBackupArgs) run(c *cli.Context) error {
	// Check the arguments before connecting.
	if c.NArg() != 1 {
		return errors.New("name one Space")
	}

	// Run the pass through the daemon's Session.
	return withSession(c, *a.statePath, *a.sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
		return a.runBackup(ctx, sess, c.Args().First())
	})
}

// runBackup runs the named Space's backup and prints each state the daemon
// streams until the pass settles.
func (a *spaceBackupArgs) runBackup(ctx context.Context, sess *s4wave_session.Session, space string) error {
	// Start the pass.
	backup, err := a.find(ctx, sess, space)
	if err != nil {
		return err
	}
	stream, err := sess.RunSpaceBackup(ctx, backup.GetId())
	if err != nil {
		return err
	}
	defer stream.Close()

	// Print each state until the pass settles.
	for {
		state, err := stream.Recv()
		if err == io.EOF {
			return errors.New("the daemon ended the backup stream before the pass finished")
		}
		if err != nil {
			return err
		}
		if _, err := os.Stdout.WriteString(spaceBackupStateText(state) + "\n"); err != nil {
			return err
		}
		if state.GetCopying() == nil {
			return spaceBackupStateError(state)
		}
	}
}

// status prints the backups on the daemon's device, optionally of one Space.
func (a *spaceBackupArgs) status(c *cli.Context) error {
	// Check the arguments before connecting.
	if c.NArg() > 1 {
		return errors.New("name at most one Space")
	}

	// Print the backups through the daemon's Session.
	return withSession(c, *a.statePath, *a.sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
		return printSpaceBackups(ctx, sess, c.Args().First(), c.String("output"))
	})
}

// printSpaceBackups prints the backups of the named Space, or all backups
// when space is empty, in the output format.
func printSpaceBackups(ctx context.Context, sess *s4wave_session.Session, space, format string) error {
	// Read the backups.
	list, err := readSpaceBackups(ctx, sess)
	if err != nil {
		return err
	}

	// Keep the named Space's backups.
	if space != "" {
		spaceID, err := s4wave_mount.ResolveSpaceID(ctx, sess, space)
		if err != nil {
			return err
		}
		kept := &account_settings.SpaceBackupList{}
		for _, state := range list.GetBackups() {
			if state.GetBackup().GetSpaceId() == spaceID {
				kept.Backups = append(kept.Backups, state)
			}
		}
		list = kept
	}

	// Print the list as JSON or YAML when asked.
	if format == "json" || format == "yaml" {
		data, err := list.MarshalJSON()
		if err != nil {
			return err
		}
		return formatOutput(data, format)
	}

	// Otherwise print a table.
	if len(list.GetBackups()) == 0 {
		_, err := os.Stdout.WriteString("No backups on this device. Add one with: spacewave space backup add --backend NAME SPACE\n")
		return err
	}
	rows := [][]string{{"BACKUP", "SPACE", "BACKEND", "STATE"}}
	for _, state := range list.GetBackups() {
		backup := state.GetBackup()
		rows = append(rows, []string{backup.GetId(), backup.GetSpaceId(), backup.GetStorageBackendId(), spaceBackupStateText(state)})
	}
	writeTable(os.Stdout, "", rows)
	return nil
}

// find resolves the backup of a Space, requiring --backup when it has several.
func (a *spaceBackupArgs) find(ctx context.Context, sess *s4wave_session.Session, space string) (*account_settings.SpaceBackup, error) {
	// Resolve the Space and read the backups.
	spaceID, err := s4wave_mount.ResolveSpaceID(ctx, sess, space)
	if err != nil {
		return nil, err
	}
	list, err := readSpaceBackups(ctx, sess)
	if err != nil {
		return nil, err
	}

	// Pick the one backup of the Space that matches --backup.
	var found *account_settings.SpaceBackup
	for _, state := range list.GetBackups() {
		backup := state.GetBackup()
		if backup.GetSpaceId() != spaceID || (a.backup != "" && backup.GetId() != a.backup) {
			continue
		}
		if found != nil {
			return nil, errors.New("this Space has several backups; choose one with --backup ID")
		}
		found = backup
	}
	if found == nil {
		return nil, errors.New("no backup of this Space here; add one with: spacewave space backup add --backend NAME SPACE")
	}
	return found, nil
}

// readSpaceBackups reads the current list of backups from the daemon's watch.
func readSpaceBackups(ctx context.Context, sess *s4wave_session.Session) (*account_settings.SpaceBackupList, error) {
	// Open the watch and read its first list.
	stream, err := sess.WatchSpaceBackups(ctx)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	return stream.Recv()
}

// spaceBackupStateText describes a backup's state in one line.
func spaceBackupStateText(state *account_settings.SpaceBackupState) string {
	switch {
	case state.GetCopying() != nil:
		p := state.GetCopying()
		return "copying: read " + strconv.FormatUint(p.GetRead(), 10) + " blocks, wrote " +
			strconv.FormatUint(p.GetWrittenBytes(), 10) + " bytes in " + strconv.FormatUint(p.GetPacks(), 10) + " packs"
	case state.GetUpToDate() != nil:
		return "up to date: " + state.GetUpToDate().GetKey()
	case state.GetIncomplete() != nil:
		inc := state.GetIncomplete()
		text := "incomplete: " + strconv.FormatUint(inc.GetHoleCount(), 10) + " blocks missing on this device"
		if holes := inc.GetHoles(); len(holes) != 0 {
			text += ", first " + holes[0].GetRef() + " (" + holes[0].GetReason() + ")"
		}
		return text + "; nothing was published"
	case state.GetWaitingUploadLimit() != nil:
		resume := time.Unix(state.GetWaitingUploadLimit().GetResumeUnixSeconds(), 0)
		return "Google Drive's daily upload limit was reached; run again after " + resume.Format(time.RFC3339)
	case state.GetWaitingQuota() != nil:
		return "Google Drive is full; free space or raise the quota, then run again"
	case state.GetWaitingSignIn() != nil:
		return "Google Drive needs you to sign in again, then run again"
	case state.GetFailed() != nil:
		return "failed: " + state.GetFailed().GetMessage()
	default:
		return "idle"
	}
}

// spaceBackupStateError returns nil for an up-to-date backup and an error
// naming any other settled state.
func spaceBackupStateError(state *account_settings.SpaceBackupState) error {
	if state.GetUpToDate() != nil {
		return nil
	}
	return errors.New(spaceBackupStateText(state))
}
