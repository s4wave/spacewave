//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_spacebackup "github.com/s4wave/spacewave/core/provider/spacebackup"
	s4wave_mount "github.com/s4wave/spacewave/sdk/mount"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"golang.org/x/term"
)

// spaceBackupStream receives streamed SpaceBackupState updates from a run.
type spaceBackupStream interface {
	// Recv returns the next SpaceBackupState, or io.EOF when the stream ends.
	Recv() (*account_settings.SpaceBackupState, error)
	// Close releases the stream.
	Close() error
}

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
	// runOutput selects the space backup run output format: pretty or plain.
	runOutput string
	// auto is the automatic switch set sets: on, off or empty to keep it.
	auto string
	// interval is the minimum interval set sets.
	interval time.Duration
	// at is the local time of day set sets: HH:MM, off/none, or empty to keep it.
	at string
	// out receives command output.
	out io.Writer
	// isTTY reports whether out is an interactive terminal; defaults to checking os.Stdout.
	isTTY func() bool
	// now returns the current time for progress timing; defaults to time.Now.
	now func() time.Time
	// connect runs fn with the session calls of the daemon's Session.
	connect func(c *cli.Context, fn func(ctx context.Context, calls spaceBackupCalls) error) error
}

// spaceBackupCalls are the session calls the space backup commands make.
type spaceBackupCalls struct {
	// resolveSpace resolves a Space name or ID to its ID.
	resolveSpace func(ctx context.Context, space string) (string, error)
	// listBackups reads the backups on the daemon's device.
	listBackups func(ctx context.Context) (*account_settings.SpaceBackupList, error)
	// setBackup saves a backup's configuration.
	setBackup func(ctx context.Context, conf *account_settings.SpaceBackup) (*account_settings.SpaceBackup, error)
	// runBackup starts a backup pass and streams its states until settled.
	runBackup func(ctx context.Context, backupID string) (spaceBackupStream, error)
}

// newSpaceBackupCalls returns the space backup session calls of sess.
func newSpaceBackupCalls(sess *s4wave_session.Session) spaceBackupCalls {
	return spaceBackupCalls{
		resolveSpace: func(ctx context.Context, space string) (string, error) {
			return s4wave_mount.ResolveSpaceID(ctx, sess, space)
		},
		listBackups: func(ctx context.Context) (*account_settings.SpaceBackupList, error) {
			return readSpaceBackups(ctx, sess)
		},
		setBackup: sess.SetSpaceBackup,
		runBackup: func(ctx context.Context, backupID string) (spaceBackupStream, error) {
			return sess.RunSpaceBackup(ctx, backupID)
		},
	}
}

// newSpaceBackupCommand builds the space backup add, run, set and status
// commands.
func newSpaceBackupCommand(statePath *string, sessionIdx *uint) *cli.Command {
	// Connect the set and status commands to the daemon's Session.
	args := &spaceBackupArgs{statePath: statePath, sessionIdx: sessionIdx, out: os.Stdout}
	args.connect = func(c *cli.Context, fn func(ctx context.Context, calls spaceBackupCalls) error) error {
		return withSession(c, *args.statePath, *args.sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
			return fn(ctx, newSpaceBackupCalls(sess))
		})
	}
	return args.command()
}

// command builds the space backup commands over a's flags.
func (a *spaceBackupArgs) command() *cli.Command {
	backupFlag := &cli.StringFlag{Name: "backup", Usage: "backup ID, when the Space has several", Destination: &a.backup}
	return &cli.Command{
		Name:  "backup",
		Usage: "back up a Space's encrypted data to Google Drive from this device",
		Subcommands: []*cli.Command{
			{
				Name:      "add",
				Usage:     "add a backup of a Space to a Google Drive backend",
				ArgsUsage: "SPACE",
				Flags: []cli.Flag{&cli.StringFlag{
					Name: "backend", Required: true, Usage: "Google Drive backend name or ID", Destination: &a.backend,
				}},
				Action: a.add,
			},
			{
				Name:      "run",
				Usage:     "run a backup now and follow it until it finishes",
				ArgsUsage: "SPACE",
				Flags: []cli.Flag{
					backupFlag,
					&cli.StringFlag{
						Name:        "output",
						Aliases:     []string{"o"},
						Usage:       "output format: pretty (default on a terminal) or plain",
						Destination: &a.runOutput,
					},
				},
				Action: a.run,
			},
			{
				Name:      "set",
				Usage:     "turn automatic backups on or off and set their schedule",
				ArgsUsage: "SPACE",
				Flags: []cli.Flag{
					backupFlag,
					&cli.StringFlag{Name: "auto", Usage: "back up after each new checkpoint: on or off", Destination: &a.auto},
					&cli.DurationFlag{Name: "interval", Usage: "least time between two automatic backups, such as 30m", Destination: &a.interval},
					&cli.StringFlag{Name: "at", Usage: "local time of day for automatic backups in 24-hour HH:MM (e.g. 02:00), or off to clear", Destination: &a.at},
				},
				Action: a.set,
			},
			{
				Name:      "status",
				Usage:     "show the backups on this device and their last results",
				ArgsUsage: "[SPACE]",
				Flags:     []cli.Flag{outputFlag()},
				Action:    a.status,
			},
			newSpaceBackupBrowseCommand(),
			a.newRestoreCommand(),
		},
	}
}

// newRestoreCommand builds the space backup restore subcommand.
func (a *spaceBackupArgs) newRestoreCommand() *cli.Command {
	return newSpaceBackupRestoreCommand(a.statePath, a.sessionIdx)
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

// run runs a backup and displays its progress until the pass settles. It fails
// unless the backup ends up to date.
func (a *spaceBackupArgs) run(c *cli.Context) error {
	// Check the arguments and output mode before connecting.
	if c.NArg() != 1 {
		return errors.New("name one Space")
	}
	pretty, err := a.usePrettyRunOutput()
	if err != nil {
		return err
	}

	// Run the pass through the daemon's Session.
	return a.connect(c, func(ctx context.Context, calls spaceBackupCalls) error {
		return a.runBackup(ctx, calls, c.Args().First(), pretty)
	})
}

// usePrettyRunOutput resolves whether space backup run renders the live
// rclone-style progress display or plain line-by-line output.
func (a *spaceBackupArgs) usePrettyRunOutput() (bool, error) {
	switch a.runOutput {
	case "":
		if a.isTTY != nil {
			return a.isTTY(), nil
		}
		return term.IsTerminal(int(os.Stdout.Fd())), nil
	case "pretty":
		return true, nil
	case "plain":
		return false, nil
	default:
		return false, errors.New("--output takes pretty or plain")
	}
}

// runBackup runs the named Space's backup and displays each state the daemon
// streams until the pass settles.
func (a *spaceBackupArgs) runBackup(ctx context.Context, calls spaceBackupCalls, space string, pretty bool) error {
	// Start the pass.
	backup, err := a.find(ctx, calls, space)
	if err != nil {
		return err
	}
	stream, err := calls.runBackup(ctx, backup.GetId())
	if err != nil {
		return err
	}
	defer stream.Close()

	// Render live rclone-style progress or plain lines until the pass settles.
	var display *backupProgressDisplay
	if pretty {
		display = newBackupProgressDisplay(a.out, space, a.now)
	}
	for {
		state, err := stream.Recv()
		if err == io.EOF {
			return errors.New("the daemon ended the backup stream before the pass finished")
		}
		if err != nil {
			return err
		}
		if display != nil {
			if err := display.Update(state); err != nil {
				return err
			}
		} else if _, err := io.WriteString(a.out, spaceBackupStateText(state)+"\n"); err != nil {
			return err
		}
		if state.GetCopying() == nil {
			return spaceBackupStateError(state)
		}
	}
}

// set changes the automatic switch, minimum interval or daily time of day of a backup.
func (a *spaceBackupArgs) set(c *cli.Context) error {
	// Check the arguments before connecting.
	if c.NArg() != 1 {
		return errors.New("name one Space")
	}
	if a.auto != "" && a.auto != "on" && a.auto != "off" {
		return errors.New("--auto takes on or off")
	}
	setInterval := c.IsSet("interval")
	setAt := c.IsSet("at")
	if a.auto == "" && !setInterval && !setAt {
		return errors.New("set --auto=on|off, --interval=DURATION, --at=HH:MM|off or a combination")
	}
	if setInterval && (a.interval < time.Second || a.interval%time.Second != 0) {
		return errors.New("--interval takes whole seconds, at least 1s")
	}
	var scheduleAt string
	if setAt {
		var err error
		scheduleAt, err = parseSpaceBackupAt(a.at)
		if err != nil {
			return err
		}
	}

	// Save the backup through the daemon's Session.
	return a.connect(c, func(ctx context.Context, calls spaceBackupCalls) error {
		return a.setBackup(ctx, calls, c.Args().First(), setInterval, setAt, scheduleAt)
	})
}

// parseSpaceBackupAt parses the --at flag into a canonical 24-hour "HH:MM"
// string, or empty for "off" and "none".
func parseSpaceBackupAt(raw string) (string, error) {
	// Accept off or none to clear the schedule time of day.
	if raw == "off" || raw == "none" {
		return "", nil
	}

	// Normalize a single-digit hour like "2:00" to "02:00" before validating.
	normalized := raw
	if len(normalized) == 4 && normalized[1] == ':' {
		normalized = "0" + normalized
	}
	if _, _, err := provider_spacebackup.ParseScheduleTimeOfDay(normalized); err != nil {
		return "", errors.Errorf("--at takes 24-hour HH:MM (e.g. 02:00), or off/none to clear: got %q", raw)
	}
	return normalized, nil
}

// setBackup saves the named Space's backup with the --auto switch, the
// --interval minimum interval when setInterval, and the --at time of day when
// setAt, then prints the result.
func (a *spaceBackupArgs) setBackup(ctx context.Context, calls spaceBackupCalls, space string, setInterval, setAt bool, scheduleAt string) error {
	// Change the backup's configuration.
	backup, err := a.find(ctx, calls, space)
	if err != nil {
		return err
	}
	conf := backup.CloneVT()
	if a.auto != "" {
		conf.Automatic = a.auto == "on"
	}
	if setInterval {
		conf.MinIntervalSeconds = uint64(a.interval / time.Second) //nolint:gosec // set checks the interval is positive.
	}
	if setAt {
		conf.ScheduleTimeOfDay = scheduleAt
	}

	// Save it and print what the daemon saved.
	saved, err := calls.setBackup(ctx, conf)
	if err != nil {
		return err
	}
	label := ", minimum interval "
	if saved.GetScheduleTimeOfDay() != "" {
		label = ", schedule "
	}
	_, err = io.WriteString(a.out, "Backup "+saved.GetId()+": automatic "+spaceBackupAutoText(saved)+
		label+spaceBackupIntervalText(saved)+"\n")
	return err
}

// status prints the backups on the daemon's device, optionally of one Space.
func (a *spaceBackupArgs) status(c *cli.Context) error {
	// Check the arguments before connecting.
	if c.NArg() > 1 {
		return errors.New("name at most one Space")
	}

	// Print the backups through the daemon's Session.
	return a.connect(c, func(ctx context.Context, calls spaceBackupCalls) error {
		return printSpaceBackups(ctx, a.out, calls, c.Args().First(), c.String("output"))
	})
}

// printSpaceBackups prints the backups of the named Space, or all backups
// when space is empty, in the output format.
func printSpaceBackups(ctx context.Context, out io.Writer, calls spaceBackupCalls, space, format string) error {
	// Read the backups.
	list, err := calls.listBackups(ctx)
	if err != nil {
		return err
	}

	// Keep the named Space's backups.
	if space != "" {
		spaceID, err := calls.resolveSpace(ctx, space)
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
		_, err := io.WriteString(out, "No backups on this device. Add one with: spacewave space backup add --backend NAME SPACE\n")
		return err
	}
	rows := [][]string{{"BACKUP", "SPACE", "BACKEND", "AUTO", "INTERVAL", "STATE"}}
	for _, state := range list.GetBackups() {
		backup := state.GetBackup()
		rows = append(rows, []string{
			backup.GetId(), backup.GetSpaceId(), backup.GetStorageBackendId(),
			spaceBackupAutoText(backup), spaceBackupIntervalText(backup), spaceBackupStateText(state),
		})
	}
	writeTable(out, "", rows)
	return nil
}

// spaceBackupAutoText describes a backup's automatic switch.
func spaceBackupAutoText(backup *account_settings.SpaceBackup) string {
	if backup.GetAutomatic() {
		return "on"
	}
	return "off"
}

// spaceBackupIntervalText describes a backup's schedule interval and optional
// daily time of day, or "none" when neither is set.
func spaceBackupIntervalText(backup *account_settings.SpaceBackup) string {
	// Format the interval portion when configured.
	tod := backup.GetScheduleTimeOfDay()
	if backup.GetMinIntervalSeconds() == 0 {
		if tod != "" {
			return "daily @ " + tod
		}
		return "none"
	}
	secs := min(backup.GetMinIntervalSeconds(), math.MaxInt64/uint64(time.Second))
	interval := (time.Duration(secs) * time.Second).String() //nolint:gosec // secs is capped to fit.
	if tod != "" {
		return interval + " @ " + tod
	}
	return interval
}

// find resolves the backup of a Space, requiring --backup when it has several.
func (a *spaceBackupArgs) find(ctx context.Context, calls spaceBackupCalls, space string) (*account_settings.SpaceBackup, error) {
	// Resolve the Space and read the backups.
	spaceID, err := calls.resolveSpace(ctx, space)
	if err != nil {
		return nil, err
	}
	list, err := calls.listBackups(ctx)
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
	case state.GetCopying().GetQueued():
		return "waiting for another backup to finish"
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
