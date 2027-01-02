//go:build !js

package spacewave_cli

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	git_lfs "github.com/s4wave/spacewave/core/git/lfs"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	block_store_ftps "github.com/s4wave/spacewave/db/block/store/ftps"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	block_store_sftp "github.com/s4wave/spacewave/db/block/store/sftp"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
	"golang.org/x/term"
)

const (
	// restorePasswordEnv holds the account password of --identity password.
	restorePasswordEnv = "SPACEWAVE_ACCOUNT_PASSWORD" //nolint:gosec // the name of a variable, not a password.
	// restorePasswordAltEnv is an alternate env var holding the recovery password.
	restorePasswordAltEnv = "SPACEWAVE_RESTORE_PASSWORD" //nolint:gosec // the name of a variable, not a password.
	// restoreGdriveTokenEnv holds a Google Drive refresh token, which skips
	// the device sign-in.
	restoreGdriveTokenEnv = "SPACEWAVE_GDRIVE_REFRESH_TOKEN" //nolint:gosec // the name of a variable, not a token.
	// identityPassword is the --identity value that reads the account password.
	identityPassword = "password"
)

// FsRestoreArgs locates a Space backup on one object store and selects the
// UnixFS object to restore from it.
type FsRestoreArgs struct {
	// gdriveFolderID is the Google Drive folder holding the backups.
	gdriveFolderID string
	// gdriveClientID is the user's Google Cloud OAuth client ID.
	gdriveClientID string
	// gdriveClientSecret is the user's Google Cloud OAuth client secret.
	gdriveClientSecret string
	// s3Endpoint is the S3 hostname.
	s3Endpoint string
	// s3Region is the S3 signing region.
	s3Region string
	// s3Bucket holds the backups.
	s3Bucket string
	// s3Insecure connects without TLS, as a local MinIO server needs.
	s3Insecure bool
	// sftp locates an SFTP server holding the backups.
	sftp ftpsArgs
	// ftps locates an FTPS server holding the backups.
	ftps ftpsArgs

	// spaceID names the Space whose backup to read.
	spaceID string
	// prefix is the backup's key prefix, instead of the Space's default.
	prefix string
	// snapshot names the index to restore, instead of the newest.
	snapshot string
	// identity is a PEM entity key file, or "password".
	identity string
	// objectKey is the UnixFS object to restore.
	objectKey string
	// verifyLfs checks each restored Git LFS object against its oid.
	verifyLfs bool

	// signIn returns a Google Drive refresh token when the environment holds
	// none. Nil runs the device sign-in.
	signIn func(ctx context.Context) (string, error)
}

// BuildFlags builds the location, selection and identity flags.
func (a *FsRestoreArgs) BuildFlags() []cli.Flag {
	base := []cli.Flag{
		&cli.StringFlag{Name: "object", Usage: "UnixFS object key in the backup", Required: true, Destination: &a.objectKey},
		&cli.BoolFlag{Name: "verify-lfs", Usage: "check that each restored Git LFS object hashes to its oid", Destination: &a.verifyLfs},
	}
	return append(a.BuildLocationFlags(true), base...)
}

// BuildLocationFlags builds the shared zero-state backup selection, identity,
// and object-store location flags.
func (a *FsRestoreArgs) BuildLocationFlags(requireIdentity bool) []cli.Flag {
	a.sftp.sftp = true
	return []cli.Flag{
		&cli.StringFlag{Name: "space", Usage: "ID of the Space whose backup to read", Destination: &a.spaceID},
		&cli.StringFlag{Name: "prefix", Usage: "backup key prefix below the location root, instead of space-backups/<space>/", Destination: &a.prefix},
		&cli.StringFlag{Name: "snapshot", Usage: "backup snapshot to read, as <seqno>-<ulid> under snapshots/; default is the newest", Destination: &a.snapshot},
		&cli.StringFlag{
			Name: "identity",
			Usage: "PEM entity key file, or \"password\" to unlock with the account password (read from " +
				restorePasswordAltEnv + ", " + restorePasswordEnv + ", or the terminal)",
			Required:    requireIdentity,
			Destination: &a.identity,
		},

		&cli.StringFlag{
			Name:        "gdrive-folder-id",
			Category:    "Google Drive",
			Usage:       "id of the Drive folder holding the backups; the sign-in comes from " + restoreGdriveTokenEnv + " or a device sign-in",
			Destination: &a.gdriveFolderID,
		},
		&cli.StringFlag{
			Name:        "gdrive-client-id",
			Category:    "Google Drive",
			Usage:       "Google Cloud OAuth client ID for Google Drive restore",
			EnvVars:     []string{gdriveClientIDEnv},
			Destination: &a.gdriveClientID,
		},
		&cli.StringFlag{
			Name:        "gdrive-client-secret",
			Category:    "Google Drive",
			Usage:       "Google Cloud OAuth client secret for Google Drive restore",
			EnvVars:     []string{gdriveClientSecretEnv},
			Destination: &a.gdriveClientSecret,
		},

		&cli.StringFlag{
			Name:        "s3-bucket",
			Category:    "S3",
			Usage:       "bucket holding the backups; the key comes from AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY or stdin",
			Destination: &a.s3Bucket,
		},
		&cli.StringFlag{Name: "s3-endpoint", Category: "S3", Usage: "S3 endpoint hostname", Destination: &a.s3Endpoint},
		&cli.StringFlag{Name: "s3-region", Category: "S3", Usage: "S3 signing region", Destination: &a.s3Region},
		&cli.BoolFlag{Name: "s3-insecure", Category: "S3", Usage: "connect to the S3 endpoint without TLS", Destination: &a.s3Insecure},

		&cli.StringFlag{Name: "sftp-host", Category: "SFTP", Usage: "SFTP server holding the backups, on port 22 unless it names one", Destination: &a.sftp.host},
		&cli.StringFlag{Name: "sftp-netrc", Category: "SFTP", Usage: "netrc file holding the SFTP login", Destination: &a.sftp.netrc},
		&cli.StringFlag{Name: "sftp-root", Category: "SFTP", Usage: "server directory holding the backup prefix", Destination: &a.sftp.root},
		&cli.StringFlag{
			Name:        "sftp-host-key",
			Category:    "SFTP",
			Usage:       "the server's host key line or SHA256 fingerprint; empty trusts the first key",
			Destination: &a.sftp.hostKey,
		},
		&cli.IntFlag{Name: "sftp-conns", Category: "SFTP", Usage: "SSH connections to the server", Value: block_store_sftp.DefaultConns, Destination: &a.sftp.conns},

		&cli.StringFlag{Name: "ftps-host", Category: "FTPS", Usage: "FTPS server holding the backups, on port 21 unless it names one", Destination: &a.ftps.host},
		&cli.StringFlag{Name: "ftps-netrc", Category: "FTPS", Usage: "netrc file holding the FTPS logins", Destination: &a.ftps.netrc},
		&cli.StringFlag{Name: "ftps-root", Category: "FTPS", Usage: "server directory holding the backup prefix", Destination: &a.ftps.root},
		&cli.IntFlag{
			Name:        "ftps-conns",
			Category:    "FTPS",
			Usage:       "most FTPS sessions open at once across the netrc logins",
			Value:       block_store_ftps.DefaultMaxSessions,
			Destination: &a.ftps.conns,
		},
	}
}

// Run restores the object into a new directory from the backup alone, with
// no daemon or account state.
func (a *FsRestoreArgs) Run(c *cli.Context) error {
	// Refuse an existing destination so recovery cannot overwrite live data.
	if c.NArg() != 1 {
		return errors.New("one new destination directory is required")
	}
	destination := c.Args().First()
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		return errors.New("restore destination already exists; choose a new directory")
	}

	// Resolve the backup prefix and read the identity before any request.
	prefix, err := a.backupPrefix()
	if err != nil {
		return err
	}
	unseal, err := a.readIdentity()
	if err != nil {
		return err
	}

	// Connect to the location.
	ctx := c.Context
	objects, bucket, closeObjects, err := a.openLocation(ctx)
	if err != nil {
		return err
	}
	defer closeObjects()

	// Select the snapshot and unseal its roots.
	key := ""
	if a.snapshot != "" {
		key, err = space_backup.IndexKeyOf(prefix, a.snapshot)
	} else {
		key, err = space_backup.NewestIndexKey(ctx, objects, bucket, prefix)
	}
	if err != nil {
		return err
	}
	index, err := space_backup.ReadIndex(ctx, objects, bucket, key)
	if err != nil {
		return err
	}
	snapshot, err := unseal(index)
	if err != nil {
		return err
	}

	// Read the packs through a store that writes nothing anywhere.
	le := logrus.NewEntry(logrus.StandardLogger())
	store := space_backup.OpenReadOnly(le, objects, bucket, prefix)
	defer store.Close()

	// Restore the object into the destination.
	if err := restoreObject(ctx, le, store, snapshot, a.objectKey, destination); err != nil {
		return err
	}
	out := c.App.Writer
	if _, err := fmt.Fprintf(out, "restored %s from %s (seqno %d) into %s\n",
		a.objectKey, strings.TrimPrefix(key, prefix), snapshot.GetWorld().GetSeqno(), destination); err != nil {
		return err
	}

	// Check the restored Git LFS objects when asked.
	if !a.verifyLfs {
		return nil
	}
	return reportLfsObjects(out, destination)
}

// backupPrefix returns the backup's key prefix from --space or --prefix.
func (a *FsRestoreArgs) backupPrefix() (string, error) {
	switch {
	case (a.spaceID == "") == (a.prefix == ""):
		return "", errors.New("set one of --space or --prefix")
	case a.prefix != "":
		return strings.TrimSuffix(a.prefix, "/") + "/", nil
	default:
		return space_backup.SpacePrefix(a.spaceID), nil
	}
}

// readIdentity reads the entity credential and returns the unsealer it
// makes. The secret stays in memory only for the unseal.
func (a *FsRestoreArgs) readIdentity() (func(*space_backup.Index) (*space_backup.Snapshot, error), error) {
	// Read the account password from the environment or the terminal.
	if a.identity == identityPassword {
		password, err := readRestorePassword()
		if err != nil {
			return nil, err
		}
		return func(index *space_backup.Index) (*space_backup.Snapshot, error) {
			defer scrub.Scrub(password)
			return space_backup.UnsealWithPassword(index, password)
		}, nil
	}

	// Read the PEM entity key file.
	pem, err := os.ReadFile(a.identity)
	if err != nil {
		return nil, errors.Wrap(err, "read --identity PEM file")
	}
	return func(index *space_backup.Index) (*space_backup.Snapshot, error) {
		defer scrub.Scrub(pem)
		return space_backup.UnsealWithPem(index, pem)
	}, nil
}

// readRestorePassword reads the account password from restorePasswordEnv,
// restorePasswordAltEnv, the terminal without echo, or the first line of stdin.
func readRestorePassword() ([]byte, error) {
	// Prefer the environment.
	if password := cmp.Or(os.Getenv(restorePasswordEnv), os.Getenv(restorePasswordAltEnv)); password != "" {
		return []byte(password), nil
	}

	// Prompt on a terminal.
	if term.IsTerminal(int(os.Stdin.Fd())) {
		password, err := readSecret("Account password")
		if err != nil {
			return nil, err
		}
		return []byte(password), nil
	}

	// Read one line of stdin.
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, errors.Wrap(err, "read account password")
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return nil, errors.Errorf("set %s or enter the account password", restorePasswordEnv)
	}
	return []byte(line), nil
}

// openLocation connects to the one object store the flags locate and
// returns it with the bucket its keys live in and its release.
func (a *FsRestoreArgs) openLocation(ctx context.Context) (block_store_s3.ObjectStore, string, func(), error) {
	// Require exactly one location.
	var set []string
	for name, value := range map[string]string{
		"--gdrive-folder-id": a.gdriveFolderID, "--s3-bucket": a.s3Bucket,
		"--sftp-host": a.sftp.host, "--ftps-host": a.ftps.host,
	} {
		if value != "" {
			set = append(set, name)
		}
	}
	if len(set) != 1 {
		return nil, "", nil, errors.New("set exactly one location: --gdrive-folder-id, --s3-bucket, --sftp-host or --ftps-host")
	}

	// Connect to the selected store.
	switch {
	case a.gdriveFolderID != "":
		return a.openGdrive(ctx)
	case a.s3Bucket != "":
		return a.openS3()
	case a.sftp.host != "":
		return openServer(&a.sftp, "sftp")
	default:
		return openServer(&a.ftps, "ftps")
	}
}

// openGdrive signs in to Google Drive and opens the backup folder.
func (a *FsRestoreArgs) openGdrive(ctx context.Context) (block_store_s3.ObjectStore, string, func(), error) {
	// Resolve the user's Google Cloud OAuth client from flags, env, or prompt.
	oauthClient, err := promptGdriveOAuthClient(
		os.Stdin,
		os.Stderr,
		int(os.Stdin.Fd()),
		block_store_gdrive.OAuthClient{
			ClientID:     a.gdriveClientID,
			ClientSecret: a.gdriveClientSecret,
		},
		false,
	)
	if err != nil {
		return nil, "", nil, err
	}

	// Take the refresh token from the environment or a device sign-in.
	token := os.Getenv(restoreGdriveTokenEnv)
	if token == "" {
		signIn := a.signIn
		if signIn == nil {
			signIn = func(ctx context.Context) (string, error) {
				flow, err := block_store_gdrive.NewDeviceFlow(oauthClient)
				if err != nil {
					return "", err
				}
				return runGdriveSignIn(ctx, os.Stderr, flow)
			}
		}
		if token, err = signIn(ctx); err != nil {
			return nil, "", nil, err
		}
	}

	// Open a client of the folder.
	client, err := block_store_gdrive.NewSignedInClient(a.gdriveFolderID, oauthClient, token)
	if err != nil {
		return nil, "", nil, err
	}
	return client, "", func() {}, nil
}

// openS3 opens the S3 bucket with credentials from the environment or stdin.
func (a *FsRestoreArgs) openS3() (block_store_s3.ObjectStore, string, func(), error) {
	// Require the endpoint and region.
	if a.s3Endpoint == "" || a.s3Region == "" {
		return nil, "", nil, errors.New("--s3-bucket needs --s3-endpoint and --s3-region")
	}

	// Build the client.
	credentials, err := readS3Credentials()
	if err != nil {
		return nil, "", nil, err
	}
	client, err := block_store_s3.BuildClient(&block_store_s3.ClientConfig{
		Endpoint:    a.s3Endpoint,
		Region:      a.s3Region,
		Credentials: credentials,
		DisableSsl:  a.s3Insecure,
	})
	if err != nil {
		return nil, "", nil, err
	}
	return client, a.s3Bucket, func() {}, nil
}

// openServer logs in to an SFTP or FTPS server from its netrc file. The root
// directory is the bucket its keys live in.
func openServer(a *ftpsArgs, flag string) (block_store_s3.ObjectStore, string, func(), error) {
	// Require the login file and the root directory.
	if a.netrc == "" || a.root == "" {
		return nil, "", nil, errors.Errorf("--%s-host needs --%s-netrc and --%s-root", flag, flag, flag)
	}

	// Connect, closing the client with the restore.
	objects, err := a.objects()
	if err != nil {
		return nil, "", nil, err
	}
	release := func() {}
	if closer, ok := objects.(interface{ Close() }); ok {
		release = closer.Close
	}
	return objects, a.root, release, nil
}

// restoreObject syncs the UnixFS directory objectKey of the snapshot's World
// into the new directory destination.
func restoreObject(ctx context.Context, le *logrus.Entry, store *block_store_s3.PackStore, snapshot *space_backup.Snapshot, objectKey, destination string) error {
	// Open the saved World root and a read transaction on it.
	engine, err := world_block.OpenSnapshot(ctx, le, store, snapshot.GetWorld().GetRootRef())
	if err != nil {
		return err
	}
	defer engine.Close()
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Open the UnixFS object to restore. The object must be a directory.
	handle, err := unixfs_world.BuildFSFromUnixfsRef(ctx, le, tx, "", &unixfs_world.UnixfsRef{ObjectKey: objectKey}, false, false, time.Time{})
	if err != nil {
		return err
	}
	defer handle.Release()
	nodeType, err := handle.GetNodeType(ctx)
	if err != nil {
		return err
	}
	if !nodeType.GetIsDirectory() {
		return errors.New("recovery object must be a directory")
	}

	// Keep partially restored data on failure for inspection.
	// Success means every file was copied.
	if err := os.Mkdir(destination, 0o700); err != nil {
		return err
	}
	return unixfs_sync.Sync(ctx, destination, handle, unixfs_sync.DeleteMode_DeleteMode_NONE, nil)
}

// lfsMismatch is a restored Git LFS object whose bytes hash to another oid.
type lfsMismatch struct {
	// path is the object's path below the restore directory.
	path string
	// sum is the hex SHA-256 of its bytes.
	sum string
}

// reportLfsObjects verifies the Git LFS objects below root, writes each
// mismatch and a summary to out, and fails when any object mismatches.
func reportLfsObjects(out io.Writer, root string) error {
	// Hash every object.
	checked, mismatches, err := verifyLfsObjects(root)
	if err != nil {
		return err
	}

	// Report each mismatch, then the count.
	for _, m := range mismatches {
		if _, err := fmt.Fprintf(out, "git lfs object %s: sha256 %s does not match its oid\n", m.path, m.sum); err != nil {
			return err
		}
	}
	if len(mismatches) != 0 {
		return errors.Errorf("%d of %d restored git lfs objects do not match their oid", len(mismatches), checked)
	}
	_, err = fmt.Fprintf(out, "verified %d git lfs objects\n", checked)
	return err
}

// verifyLfsObjects hashes each file below root in the objects/<aa>/<bb>/<oid>
// layout git-lfs and the Git LFS store use, and returns how many it checked
// and those whose SHA-256 is not their oid.
func verifyLfsObjects(root string) (int, []lfsMismatch, error) {
	var checked int
	var mismatches []lfsMismatch
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		// Visit only regular files in the object layout.
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		oid, ok := lfsObjectOid(rel)
		if !ok {
			return nil
		}

		// Hash the file and compare it with its oid.
		sum, err := sha256File(path)
		if err != nil {
			return err
		}
		checked++
		if sum != oid {
			mismatches = append(mismatches, lfsMismatch{path: filepath.ToSlash(rel), sum: sum})
		}
		return nil
	})
	return checked, mismatches, err
}

// lfsObjectOid returns the oid of a relative path in the
// objects/<oid[0:2]>/<oid[2:4]>/<oid> layout.
func lfsObjectOid(rel string) (string, bool) {
	// Take the file name as the oid.
	parts := strings.Split(filepath.ToSlash(rel), "/")
	n := len(parts)
	if n < 4 {
		return "", false
	}
	oid := parts[n-1]
	if git_lfs.ValidateOid(oid) != nil {
		return "", false
	}

	// Require the objects folder and the oid's two fan-out folders.
	return oid, parts[n-4] == "objects" && parts[n-3] == oid[0:2] && parts[n-2] == oid[2:4]
}

// sha256File returns the hex SHA-256 of a file's bytes.
func sha256File(path string) (string, error) {
	// Open the file.
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	// Hash its bytes.
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// newFsRestoreCommand builds the standalone backup restore command.
func newFsRestoreCommand() *cli.Command {
	args := &FsRestoreArgs{}
	return &cli.Command{
		Name:      "restore",
		Usage:     "restore a UnixFS object from a Space backup into a new local directory",
		ArgsUsage: "NEW_DIRECTORY",
		Description: "Reads a backup on Google Drive, S3, SFTP or FTPS with no daemon or\n" +
			"account on this device. Set one location: --gdrive-folder-id,\n" +
			"--s3-bucket, --sftp-host or --ftps-host, and the Space with --space\n" +
			"or the backup's key prefix with --prefix. The newest snapshot is\n" +
			"restored unless --snapshot names one. --identity unlocks it with a\n" +
			"PEM entity key file, such as the key auth backup generate wrote, or\n" +
			"with the account password when set to \"password\". The command\n" +
			"never writes to or deletes from the location.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}
