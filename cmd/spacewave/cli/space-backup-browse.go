//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_browse "github.com/s4wave/spacewave/core/space/backup/browse"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	"github.com/sirupsen/logrus"
	"golang.org/x/term"
)

// spaceBackupBrowseArgs holds the flags and I/O streams of spacewave space
// backup browse (aliased as mount).
type spaceBackupBrowseArgs struct {
	// location reuses the standalone zero-state backup location and identity flags.
	location FsRestoreArgs
	// listSnapshots prints all snapshot names in the backup and exits.
	listSnapshots bool
	// listObjects prints all World objects in the mounted snapshot and exits.
	listObjects bool
	// lsPath lists a World object or UnixFS directory path and exits.
	lsPath string
	// catPath streams a UnixFS file path to stdout and exits.
	catPath string
	// in reads terminal input for interactive browsing (defaults to os.Stdin).
	in io.Reader
	// out writes command and TUI output (defaults to c.App.Writer / os.Stdout).
	out io.Writer
}

// newSpaceBackupBrowseCommand builds the space backup browse (alias mount)
// subcommand for read-only inspection of encrypted backups with zero local state.
func newSpaceBackupBrowseCommand() *cli.Command {
	args := &spaceBackupBrowseArgs{
		in:  os.Stdin,
		out: os.Stdout,
	}
	return args.command()
}

// command builds the cli.Command bound to a.
func (a *spaceBackupBrowseArgs) command() *cli.Command {
	return &cli.Command{
		Name:    "browse",
		Aliases: []string{"mount"},
		Usage:   "mount and browse an encrypted Space backup read-only with no local state",
		Description: "Connects directly to Google Drive, S3, SFTP, or FTPS with no daemon or local\n" +
			"account state, unseals a backup snapshot read-only, and lets you inspect\n" +
			"snapshots, World objects, UnixFS directories/files, Git refs, and Secret\n" +
			"metadata (never dumping secret values). Launches an interactive TUI browser\n" +
			"on a terminal, or runs non-interactively with --list-snapshots, --objects,\n" +
			"--ls, or --cat. Strictly read-only: never writes to or deletes from the store.",
		Flags:  a.BuildFlags(),
		Action: a.Run,
	}
}

// BuildFlags returns all flags accepted by spacewave space backup browse.
func (a *spaceBackupBrowseArgs) BuildFlags() []cli.Flag {
	return append(
		a.location.BuildLocationFlags(false),
		&cli.BoolFlag{
			Name:        "list-snapshots",
			Usage:       "list available snapshots in the backup (newest first) and exit",
			Destination: &a.listSnapshots,
		},
		&cli.BoolFlag{
			Name:        "objects",
			Usage:       "list all World objects in the mounted snapshot and exit",
			Destination: &a.listObjects,
		},
		&cli.StringFlag{
			Name:        "ls",
			Usage:       "list entries at <object-key> or <object-key>/<subpath> (use / for all objects) and exit",
			Destination: &a.lsPath,
		},
		&cli.StringFlag{
			Name:        "cat",
			Usage:       "write the raw contents of a UnixFS file at <object-key>/<file-path> to stdout and exit",
			Destination: &a.catPath,
		},
	)
}

// Run opens the backup store read-only and either executes one of the
// non-interactive inspection flags or starts the interactive TUI browser.
func (a *spaceBackupBrowseArgs) Run(c *cli.Context) error {
	// Resolve output writer and validate mutually exclusive action flags.
	out := a.out
	if c.App != nil && c.App.Writer != nil {
		out = c.App.Writer
	}
	if out == nil {
		out = os.Stdout
	}
	if err := a.validateModeFlags(c); err != nil {
		return err
	}

	// Resolve backup prefix and open the read-only object store.
	prefix, err := a.location.backupPrefix()
	if err != nil {
		return err
	}
	ctx := c.Context
	objects, bucket, closeObjects, err := a.location.openLocation(ctx)
	if err != nil {
		return err
	}
	defer closeObjects()

	// List available snapshots and exit early when --list-snapshots is set.
	snapshots, err := space_backup.ListIndexKeys(ctx, objects, bucket, prefix)
	if err != nil {
		return err
	}
	if a.listSnapshots {
		return writeSnapshotList(out, snapshots)
	}
	if len(snapshots) == 0 {
		return errors.Errorf("no backup snapshot found under %s%s", prefix, space_backup.IndexDir)
	}

	// Require --identity to unseal the selected snapshot read-only.
	if strings.TrimSpace(a.location.identity) == "" {
		return errors.New("--identity is required to unseal a backup snapshot (use a PEM file or \"password\")")
	}
	unseal, err := a.location.readIdentity()
	if err != nil {
		return err
	}
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.WarnLevel)
	mounted, err := space_backup_restore.Mount(ctx, le, objects, bucket, prefix, a.location.snapshot, unseal)
	if err != nil {
		return err
	}
	defer func() { _ = mounted.Close() }()

	// Dispatch non-interactive inspection modes first.
	switch {
	case a.listObjects:
		return writeWorldObjectsTable(ctx, out, mounted, len(snapshots))
	case c.IsSet("ls"):
		return runBackupBrowseLs(ctx, out, mounted, a.lsPath)
	case c.IsSet("cat"):
		return runBackupBrowseCat(ctx, out, mounted, a.catPath)
	}

	// Launch the interactive TUI when attached to a terminal; otherwise print
	// the mounted snapshot's World object table.
	inFD := int(os.Stdin.Fd())
	outFD := int(os.Stdout.Fd())
	if out != os.Stdout || !term.IsTerminal(inFD) || !term.IsTerminal(outFD) {
		return writeWorldObjectsTable(ctx, out, mounted, len(snapshots))
	}
	tui := newBackupBrowseTUI(mounted, len(snapshots))
	if err := tui.LoadRoot(ctx); err != nil {
		return err
	}
	in := a.in
	if in == nil {
		in = os.Stdin
	}
	return tui.RunTerminal(ctx, inFD, outFD, in, out)
}

// validateModeFlags ensures at most one non-interactive output flag is set.
func (a *spaceBackupBrowseArgs) validateModeFlags(c *cli.Context) error {
	// Count how many mutually exclusive output flags were specified.
	count := 0
	if a.listSnapshots {
		count++
	}
	if a.listObjects {
		count++
	}
	if c.IsSet("ls") {
		count++
	}
	if c.IsSet("cat") {
		count++
	}
	if count > 1 {
		return errors.New("set at most one of --list-snapshots, --objects, --ls, or --cat")
	}
	return nil
}

// writeSnapshotList writes snapshot names newest-first, one per line.
func writeSnapshotList(out io.Writer, snapshots []string) error {
	if len(snapshots) == 0 {
		_, err := io.WriteString(out, "No snapshots found.\n")
		return err
	}
	for _, name := range snapshots {
		if _, err := io.WriteString(out, name+"\n"); err != nil {
			return err
		}
	}
	return nil
}

// writeWorldObjectsTable writes a header and aligned table of all World
// objects in mounted.
func writeWorldObjectsTable(
	ctx context.Context,
	out io.Writer,
	mounted *space_backup_restore.MountedBackup,
	snapshotCount int,
) error {
	// List every typed World object in the mounted snapshot.
	entries, err := mounted.ListWorldObjects(ctx)
	if err != nil {
		return err
	}

	// Print the snapshot header followed by the object table.
	header := "Snapshot: " + strings.TrimPrefix(mounted.IndexKey(), space_backup.IndexDir) +
		" (seqno " + strconv.FormatUint(mounted.Seqno(), 10) +
		", " + strconv.Itoa(snapshotCount) + " snapshots)\n"
	if _, err := io.WriteString(out, header); err != nil {
		return err
	}
	if len(entries) == 0 {
		_, err := io.WriteString(out, "No World objects in snapshot.\n")
		return err
	}
	rows := make([][]string, 0, len(entries)+1)
	rows = append(rows, []string{"KIND", "OBJECT", "DETAILS"})
	for _, obj := range entries {
		rows = append(rows, []string{obj.Kind, obj.Key, obj.Summary})
	}
	writeTable(out, "", rows)
	return nil
}

// runBackupBrowseLs lists a World object root or a UnixFS directory path.
func runBackupBrowseLs(
	ctx context.Context,
	out io.Writer,
	mounted *space_backup_restore.MountedBackup,
	targetPath string,
) error {
	// Treat empty, ".", or "/" as a request to list all World objects.
	trimmed := strings.Trim(strings.TrimSpace(targetPath), "/")
	if trimmed == "" || trimmed == "." {
		return writeWorldObjectsTable(ctx, out, mounted, 1)
	}

	// Resolve targetPath to a World object and optional subpath.
	obj, subPath, err := resolveWorldObjectPath(ctx, mounted, trimmed)
	if err != nil {
		return err
	}

	// Format the listing according to the object's kind.
	switch obj.Kind {
	case space_backup_browse.ObjectKindUnixFS:
		entries, err := mounted.ListUnixFSDir(ctx, obj.Key, subPath)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return nil
		}
		rows := make([][]string, 0, len(entries)+1)
		rows = append(rows, []string{"MODE", "SIZE", "NAME"})
		for _, ent := range entries {
			name := ent.Name
			if ent.IsDir {
				name += "/"
			} else if ent.IsSymlink && ent.LinkTarget != "" {
				name += " -> " + ent.LinkTarget
			}
			sizeStr := strconv.FormatUint(ent.Size, 10)
			if ent.IsDir {
				sizeStr = "-"
			}
			rows = append(rows, []string{ent.Mode.String(), sizeStr, name})
		}
		writeTable(out, "", rows)
		return nil

	case space_backup_browse.ObjectKindGitRepo:
		if subPath != "" {
			return errors.Errorf("git repository %s does not support subpath %q", obj.Key, subPath)
		}
		summary, err := mounted.InspectGitRepo(ctx, obj.Key)
		if err != nil {
			return err
		}
		rows := make([][]string, 0, len(summary.Refs)+2)
		rows = append(rows, []string{"REF", "TARGET"})
		if summary.Head != "" {
			rows = append(rows, []string{"HEAD", summary.Head})
		}
		for _, ref := range summary.Refs {
			rows = append(rows, []string{ref.Name, ref.Target})
		}
		writeTable(out, "", rows)
		return nil

	case space_backup_browse.ObjectKindSecret:
		if subPath != "" {
			return errors.Errorf("secret %s does not support subpath %q", obj.Key, subPath)
		}
		sec := mounted.InspectSecret(obj.Key)
		rows := [][]string{
			{"OBJECT", "STATUS", "BYTES"},
			{sec.ObjectKey, secretStatusLabel(sec), strconv.Itoa(sec.PayloadBytes)},
		}
		writeTable(out, "", rows)
		return nil

	default:
		rows := [][]string{
			{"OBJECT", "TYPES"},
			{obj.Key, strings.Join(obj.Types, ", ")},
		}
		writeTable(out, "", rows)
		return nil
	}
}

// runBackupBrowseCat streams the raw bytes of a UnixFS file to out.
func runBackupBrowseCat(
	ctx context.Context,
	out io.Writer,
	mounted *space_backup_restore.MountedBackup,
	targetPath string,
) error {
	// Resolve targetPath to a UnixFS World object and non-empty file path.
	trimmed := strings.Trim(strings.TrimSpace(targetPath), "/")
	if trimmed == "" {
		return errors.New("--cat requires <object-key>/<file-path>")
	}
	obj, subPath, err := resolveWorldObjectPath(ctx, mounted, trimmed)
	if err != nil {
		return err
	}
	if obj.Kind != space_backup_browse.ObjectKindUnixFS {
		return errors.Errorf("object %s is %s, not a UnixFS object", obj.Key, obj.Kind)
	}
	if subPath == "" {
		return errors.Errorf("--cat requires a file path inside %s", obj.Key)
	}

	// Stream the file bytes read-only to out.
	_, err = mounted.CopyUnixFSFile(ctx, obj.Key, subPath, out)
	return err
}

// resolveWorldObjectPath matches the longest World object key prefix of
// rawPath and returns the matched entry and the remaining subpath.
func resolveWorldObjectPath(
	ctx context.Context,
	mounted *space_backup_restore.MountedBackup,
	rawPath string,
) (space_backup_browse.WorldObjectEntry, string, error) {
	// Clean rawPath and list all World objects in the mounted snapshot.
	clean := strings.TrimPrefix(path.Clean("/"+rawPath), "/")
	objects, err := mounted.ListWorldObjects(ctx)
	if err != nil {
		return space_backup_browse.WorldObjectEntry{}, "", err
	}

	// Select the longest matching World object key prefix.
	var best space_backup_browse.WorldObjectEntry
	bestMatched := false
	for _, obj := range objects {
		if clean == obj.Key || strings.HasPrefix(clean, obj.Key+"/") {
			if !bestMatched || len(obj.Key) > len(best.Key) {
				best = obj
				bestMatched = true
			}
		}
	}
	if !bestMatched {
		return space_backup_browse.WorldObjectEntry{}, "", errors.Errorf("world object not found for path %q", rawPath)
	}
	subPath := strings.TrimPrefix(strings.TrimPrefix(clean, best.Key), "/")
	return best, subPath, nil
}

// secretStatusLabel formats a SecretSummary status without revealing values.
func secretStatusLabel(sec *space_backup_browse.SecretSummary) string {
	switch {
	case sec.Skipped:
		if sec.SkipReason != "" {
			return "skipped: " + sec.SkipReason
		}
		return "skipped"
	case sec.Sealed:
		return "sealed (value hidden)"
	default:
		return "metadata only"
	}
}
