//go:build !js

package spacewave_cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	"github.com/sirupsen/logrus"
)

// runSpaceBackupBrowse invokes spacewave space backup <subcmd> with args and
// returns its captured stdout/stderr and error.
func runSpaceBackupBrowse(t *testing.T, subcmd string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	statePath := ""
	var sessionIdx uint
	app := &cli.App{
		Name:      "spacewave",
		Writer:    &out,
		ErrWriter: &out,
		Commands: []*cli.Command{
			{
				Name:        "space",
				Subcommands: []*cli.Command{newSpaceBackupCommand(&statePath, &sessionIdx)},
			},
		},
	}
	argv := append([]string{"spacewave", "space", "backup", subcmd}, args...)
	err := app.RunContext(t.Context(), argv)
	return out.String(), err
}

// TestSpaceBackupBrowseGdrive mounts and browses a real encrypted Space backup
// on a fake Google Drive with zero local account or daemon state, verifying
// snapshot listing, object listing, directory listing, file streaming, TUI
// navigation, and strictly zero writes or deletes to Drive.
func TestSpaceBackupBrowseGdrive(t *testing.T) {
	// Back up a World twice to a fake Drive, then clear recorded Drive calls.
	bk := newRestoreBackup(t)
	bk.drive.ResetCalls()
	t.Setenv(restoreGdriveTokenEnv, bk.oauth.RefreshToken())
	location := []string{
		"--gdrive-folder-id", bk.drive.RootID(),
		"--space", fsRestoreTestSpace,
	}

	// List available snapshots without requiring --identity.
	out, err := runSpaceBackupBrowse(t, "browse", append(location, "--list-snapshots")...)
	if err != nil {
		t.Fatalf("list snapshots: %v\n%s", err, out)
	}
	snapLines := strings.Split(strings.TrimSpace(out), "\n")
	if len(snapLines) != 2 {
		t.Fatalf("expected 2 snapshots, got %d:\n%s", len(snapLines), out)
	}
	if snapLines[1] != bk.first {
		t.Fatalf("expected oldest snapshot %s second, got %v", bk.first, snapLines)
	}

	// List World objects in the newest snapshot using SPACEWAVE_RESTORE_PASSWORD.
	t.Setenv(restorePasswordEnv, "")
	t.Setenv(restorePasswordAltEnv, fsRestoreTestPassword)
	out, err = runSpaceBackupBrowse(t, "browse", append(location, "--identity", identityPassword, "--objects")...)
	if err != nil {
		t.Fatalf("list objects: %v\n%s", err, out)
	}
	if !strings.Contains(out, fsRestoreTestObject) || !strings.Contains(out, "unixfs") || !strings.Contains(out, "2 snapshots") {
		t.Fatalf("unexpected --objects output:\n%s", out)
	}

	// List root and nested UnixFS directories in the newest snapshot.
	out, err = runSpaceBackupBrowse(t, "browse", append(location, "--identity", identityPassword, "--ls", fsRestoreTestObject)...)
	if err != nil {
		t.Fatalf("ls root: %v\n%s", err, out)
	}
	for _, want := range []string{"empty/", "src/", "README.md", "notes.txt"} {
		if !strings.Contains(out, want) {
			t.Fatalf("--ls root missing %q:\n%s", want, out)
		}
	}
	out, err = runSpaceBackupBrowse(t, "browse", append(location, "--identity", identityPassword, "--ls", fsRestoreTestObject+"/src")...)
	if err != nil {
		t.Fatalf("ls src: %v\n%s", err, out)
	}
	if !strings.Contains(out, "deep/") || !strings.Contains(out, "main.go") {
		t.Fatalf("--ls src output:\n%s", out)
	}

	// Stream small and multi-block files with --cat and verify exact bytes.
	out, err = runSpaceBackupBrowse(t, "browse", append(location, "--identity", identityPassword, "--cat", fsRestoreTestObject+"/README.md")...)
	if err != nil {
		t.Fatalf("cat README.md: %v", err)
	}
	if out != "restore me\n" {
		t.Fatalf("cat README.md = %q, want %q", out, "restore me\n")
	}
	wantBig, err := os.ReadFile(filepath.Join(bk.secondDir, "src", "deep", "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	gotBig, err := runSpaceBackupBrowse(t, "browse", append(location, "--identity", identityPassword, "--cat", fsRestoreTestObject+"/src/deep/big.bin")...)
	if err != nil {
		t.Fatalf("cat big.bin: %v", err)
	}
	if gotBig != string(wantBig) {
		t.Fatalf("cat big.bin length %d != want %d", len(gotBig), len(wantBig))
	}

	// Mount the older named snapshot with the PEM key and confirm notes.txt is absent.
	out, err = runSpaceBackupBrowse(t, "browse", append(location, "--identity", bk.pemFile, "--snapshot", bk.first, "--ls", fsRestoreTestObject)...)
	if err != nil {
		t.Fatalf("ls older snapshot: %v\n%s", err, out)
	}
	if strings.Contains(out, "notes.txt") || !strings.Contains(out, "README.md") {
		t.Fatalf("older snapshot --ls unexpected:\n%s", out)
	}

	// Exercise the interactive TUI browser navigation over the mounted backup.
	verifyBrowseTUINavigation(t, bk)

	// Confirm strictly zero writes or deletes hit the fake Google Drive server.
	if n := bk.drive.Count(gdrivetest.KindDelete); n != 0 {
		t.Fatalf("drive saw %d deletes during read-only browse", n)
	}
	if n := bk.drive.Count(gdrivetest.KindCreate, gdrivetest.KindMultipart, gdrivetest.KindResumable, gdrivetest.KindChunk, gdrivetest.KindUpdate); n != 0 {
		t.Fatalf("drive saw %d writes during read-only browse", n)
	}
}

// verifyBrowseTUINavigation exercises the backupBrowseTUI state machine against
// a real read-only MountedBackup on bk.drive.
func verifyBrowseTUINavigation(t *testing.T, bk *restoreBackup) {
	t.Helper()
	ctx := t.Context()

	// Open the read-only MountedBackup directly with the PEM key.
	pemData, err := os.ReadFile(bk.pemFile)
	if err != nil {
		t.Fatal(err)
	}
	client, err := block_store_gdrive.NewSignedInClient(
		bk.drive.RootID(),
		block_store_gdrive.OAuthClient{
			ClientID:     os.Getenv(gdriveClientIDEnv),
			ClientSecret: os.Getenv(gdriveClientSecretEnv),
		},
		bk.oauth.RefreshToken(),
	)
	if err != nil {
		t.Fatal(err)
	}
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.WarnLevel)
	mounted, err := space_backup_restore.Mount(
		ctx,
		le,
		client,
		"",
		space_backup.SpacePrefix(fsRestoreTestSpace),
		"",
		func(index *space_backup.Index) (*space_backup.Snapshot, error) {
			return space_backup.UnsealWithPem(index, pemData)
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mounted.Close() }()

	// Load root objects and verify fs/repo appears.
	tui := newBackupBrowseTUI(mounted, 2)
	if err := tui.LoadRoot(ctx); err != nil {
		t.Fatal(err)
	}
	frame := tui.Render(100, 24)
	if !strings.Contains(frame, "read-only") || !strings.Contains(frame, fsRestoreTestObject) {
		t.Fatalf("root TUI frame missing expected content:\n%s", frame)
	}

	// Open fs/repo, descend into src/, and preview main.go.
	tui.HandleKey(ctx, []byte{'\r'}, 10)
	frame = tui.Render(100, 24)
	if !strings.Contains(frame, "src/") || !strings.Contains(frame, "README.md") {
		t.Fatalf("object root frame missing expected entries:\n%s", frame)
	}
	for i, ent := range tui.entries {
		if ent.Name == "src" {
			tui.cursor = i
			break
		}
	}
	tui.HandleKey(ctx, []byte{'\r'}, 10)
	frame = tui.Render(100, 24)
	if !strings.Contains(frame, "main.go") {
		t.Fatalf("src/ frame missing main.go:\n%s", frame)
	}
	for i, ent := range tui.entries {
		if ent.Name == "main.go" {
			tui.cursor = i
			break
		}
	}
	tui.HandleKey(ctx, []byte{'\r'}, 10)
	frame = tui.Render(100, 24)
	if !strings.Contains(frame, "package main") {
		t.Fatalf("file preview frame missing file contents:\n%s", frame)
	}

	// Navigate back up to root and quit cleanly.
	if tui.HandleKey(ctx, []byte{0x7f}, 10) {
		t.Fatal("backspace from preview should not quit")
	}
	tui.HandleKey(ctx, []byte{'h'}, 10)
	tui.HandleKey(ctx, []byte{0x1b}, 10)
	if tui.mode != browseModeObjects {
		t.Fatalf("expected objects mode after backing out, got %d", tui.mode)
	}
	if !tui.HandleKey(ctx, []byte{'q'}, 10) {
		t.Fatal("q from root should quit")
	}
}

// TestSpaceBackupMountAliasAndErrors verifies the mount alias, flag validation,
// and error paths without writing anything to Drive.
func TestSpaceBackupMountAliasAndErrors(t *testing.T) {
	// Set up a backup on a fake Drive and reset call counters.
	bk := newRestoreBackup(t)
	bk.drive.ResetCalls()
	t.Setenv(restoreGdriveTokenEnv, bk.oauth.RefreshToken())
	t.Setenv(restorePasswordEnv, "")
	t.Setenv(restorePasswordAltEnv, fsRestoreTestPassword)
	location := []string{
		"--gdrive-folder-id", bk.drive.RootID(),
		"--space", fsRestoreTestSpace,
	}

	// Verify the "mount" alias works identically to "browse".
	out, err := runSpaceBackupBrowse(t, "mount", append(location, "--identity", identityPassword, "--objects")...)
	if err != nil {
		t.Fatalf("mount alias: %v\n%s", err, out)
	}
	if !strings.Contains(out, fsRestoreTestObject) {
		t.Fatalf("mount alias output missing %s:\n%s", fsRestoreTestObject, out)
	}

	// Reject missing --identity when unsealing, conflicting mode flags, and wrong password.
	if _, err := runSpaceBackupBrowse(t, "mount", append(location, "--objects")...); err == nil || !strings.Contains(err.Error(), "--identity is required") {
		t.Fatalf("expected missing --identity error, got %v", err)
	}
	if _, err := runSpaceBackupBrowse(t, "mount", append(location, "--identity", bk.pemFile, "--objects", "--ls", fsRestoreTestObject)...); err == nil || !strings.Contains(err.Error(), "at most one") {
		t.Fatalf("expected conflicting mode flags error, got %v", err)
	}
	t.Setenv(restorePasswordAltEnv, "wrong password")
	if _, err := runSpaceBackupBrowse(t, "mount", append(location, "--identity", identityPassword, "--objects")...); err == nil || !strings.Contains(err.Error(), "password does not unlock") {
		t.Fatalf("expected wrong password error, got %v", err)
	}

	// Confirm zero writes or deletes hit Drive.
	if n := bk.drive.Count(gdrivetest.KindDelete); n != 0 {
		t.Fatalf("drive saw %d deletes", n)
	}
	if n := bk.drive.Count(gdrivetest.KindCreate, gdrivetest.KindMultipart, gdrivetest.KindResumable, gdrivetest.KindChunk, gdrivetest.KindUpdate); n != 0 {
		t.Fatalf("drive saw %d writes", n)
	}
}
