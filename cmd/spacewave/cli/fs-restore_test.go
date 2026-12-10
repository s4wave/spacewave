//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/config"
	auth_password "github.com/s4wave/spacewave/auth/method/password"
	git_lfs "github.com/s4wave/spacewave/core/git/lfs"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	"github.com/s4wave/spacewave/db/block"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

const (
	// fsRestoreTestSpace is the Space id of the test backup.
	fsRestoreTestSpace = "01jtestspace0000000000000"
	// fsRestoreTestObject is the UnixFS object the test backs up.
	fsRestoreTestObject = "fs/repo"
	// fsRestoreTestPassword is the account password of the test entity.
	fsRestoreTestPassword = "correct horse battery staple" //nolint:gosec // a test password.
)

// restoreBackup is a Space World backed up twice to a fake Drive: snapshot
// first holds the tree of firstDir, and the newer one adds a corrupt Git LFS
// object, giving the tree of secondDir.
type restoreBackup struct {
	// drive is the fake Drive holding the backup.
	drive *gdrivetest.Server
	// oauth issues the Drive sign-in.
	oauth *gdrivetest.OAuthServer
	// pemFile is the entity's PEM key file.
	pemFile string
	// first is the name of the older snapshot below snapshots/.
	first string
	// firstDir and secondDir hold the tree each snapshot covers.
	firstDir, secondDir string
}

// newRestoreBackup writes a source tree into an encrypted World, backs it up
// to a fake Drive with a backup pass, changes it and backs it up again.
func newRestoreBackup(t *testing.T) *restoreBackup {
	// Start a testbed whose volume holds the World's encrypted blocks.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.WarnLevel)
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Encrypt every block with an inline transform the index carries.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	transform, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      key,
	}})
	if err != nil {
		t.Fatal(err)
	}

	// Open a World engine on an empty encrypted cursor and create the object.
	cursor, _, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), transform, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cursor.Release)
	engine, err := world_block.NewEngine(ctx, le, cursor, world.NewSchema(unixfs_world.UnixfsTypes).LookupOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	ws := world.NewEngineWorldState(engine, true)
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", fsRestoreTestObject, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}

	// Seal to a PEM entity key and to the account password's key.
	priv, pemPub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pemData, err := keypem.MarshalPrivKeyPem(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemFile := filepath.Join(t.TempDir(), "entity.pem")
	if err := os.WriteFile(pemFile, pemData, 0o600); err != nil {
		t.Fatal(err)
	}
	_, pwPriv, err := auth_password.BuildParametersWithUsernamePassword("account", []byte(fsRestoreTestPassword))
	if err != nil {
		t.Fatal(err)
	}

	// Serve a fake Drive and its sign-in.
	bk := &restoreBackup{drive: gdrivetest.New(t), pemFile: pemFile}
	bk.oauth = useRestoreDrive(t, bk.drive)
	local := kvtx_inmem.NewStore()
	client, err := block_store_gdrive.NewClient(block_store_gdrive.Config{
		RootFolderID: bk.drive.RootID(),
		Endpoint:     bk.drive.URL(),
		HTTPClient:   bk.drive.HTTPClient(),
		MinBackoff:   time.Millisecond,
		MaxBackoff:   4 * time.Millisecond,
		MaxAttempts:  3,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Back up a tree with a nested directory, an empty one and a valid Git
	// LFS object.
	src := t.TempDir()
	big := make([]byte, 700<<10)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	writeTree(t, src, map[string][]byte{
		"README.md":                       []byte("restore me\n"),
		"src/main.go":                     []byte("package main\n"),
		"src/deep/big.bin":                big,
		lfsPath([]byte("lfs object one")): []byte("lfs object one"),
	})
	if err := os.Mkdir(filepath.Join(src, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	pass := func() string {
		syncWorld(t, le, engine, src)
		return runRestorePass(t, le, engine, transform, tb.Volume, local, client, []crypto.PubKey{pemPub, pwPriv.GetPublic()})
	}
	bk.first = pass()
	bk.firstDir = copyTree(t, src)

	// Back up the tree again with a file whose bytes do not match its oid.
	writeTree(t, src, map[string][]byte{
		"notes.txt":                       []byte("second pass\n"),
		lfsPath([]byte("lfs object two")): []byte("tampered bytes"),
	})
	if second := pass(); second == bk.first {
		t.Fatal("second pass published no new snapshot")
	}
	bk.secondDir = copyTree(t, src)
	return bk
}

// useRestoreDrive points Drive clients and sign-ins at drive and a fake OAuth
// server until the test ends.
func useRestoreDrive(t *testing.T, drive *gdrivetest.Server) *gdrivetest.OAuthServer {
	// Configure a test OAuth client.
	prevID, prevSecret := block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret
	block_store_gdrive.OAuthClientID = "restore-test.apps.googleusercontent.com"
	block_store_gdrive.OAuthClientSecret = "restore-test-secret"
	t.Cleanup(func() {
		block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret = prevID, prevSecret
	})

	// Serve the OAuth endpoints and route the API to drive.
	oauth := gdrivetest.NewOAuth(t, block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret)
	t.Cleanup(block_store_gdrive.SetEndpoints(block_store_gdrive.Endpoints{
		DeviceAuthURL: oauth.DeviceAuthURL(),
		TokenURL:      oauth.TokenURL(),
		API:           drive.URL(),
	}))
	return oauth
}

// lfsPath returns the objects/<aa>/<bb>/<oid> path of the oid of data.
func lfsPath(data []byte) string {
	sum := sha256.Sum256(data)
	return git_lfs.ObjectPath(hex.EncodeToString(sum[:]))
}

// writeTree writes files below dir, creating their directories.
func writeTree(t *testing.T, dir string, files map[string][]byte) {
	for name, data := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// copyTree copies dir into a new directory, keeping a record of the tree a
// snapshot covers.
func copyTree(t *testing.T, dir string) string {
	// Copy each directory and file.
	out := filepath.Join(t.TempDir(), "tree")
	if err := os.CopyFS(out, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	return out
}

// syncWorld syncs the source directory into the UnixFS object and flushes
// the World root.
func syncWorld(t *testing.T, le *logrus.Entry, engine *world_block.Engine, src string) {
	// Open a writer of the object.
	ctx := t.Context()
	ws := world.NewEngineWorldState(engine, true)
	writer, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, le, ws, fsRestoreTestObject, unixfs_world.FSType_FSType_FS_NODE, "")
	defer writer.Release()
	handle, err := unixfs.NewFSHandle(writer)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()

	// Sync the tree and flush the root.
	if err := unixfs_sync.SyncFromFS(ctx, handle, os.DirFS(src), unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}
}

// runRestorePass runs one backup pass of the World's current root to the
// Drive client and returns the name of the snapshot it published.
func runRestorePass(
	t *testing.T,
	le *logrus.Entry,
	engine *world_block.Engine,
	transform *block_transform.Config,
	source block.StoreOps,
	local kvtx.Store,
	client *block_store_gdrive.Client,
	recipients []crypto.PubKey,
) string {
	// Snapshot the World root with its inline transform.
	ctx := t.Context()
	root := engine.GetRootRef()
	root.TransformConf, root.TransformConfRef = transform.CloneVT(), nil
	seqno, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Run the pass and require a published index.
	prefix := space_backup.SpacePrefix(fsRestoreTestSpace)
	pass := &space_backup.Pass{
		Log:               le,
		Snapshot:          &space_backup.Snapshot{World: &s4wave_world.WorldRootSnapshot{RootRef: root, Seqno: seqno}},
		Source:            source,
		Local:             local,
		Destination:       "drive/" + fsRestoreTestSpace,
		Prefix:            prefix,
		RootTypes:         packcopy_world.RootTypes{unixfs_world.FSNodeTypeID: unixfs_block.NewFSNodeBlock},
		ProviderAccountID: "account",
		EntityID:          "entity",
		Recipients:        recipients,
		Open: func(_ context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
			store := block_store_s3.NewPackStore(le, client, "", prefix, &block_store_s3.PackStoreOptions{KeepPacks: true, SoleWriter: true, Index: index})
			return store, client, store.Close, nil
		},
	}
	out, err := pass.Run(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Published == nil {
		t.Fatalf("backup pass published nothing: %v", out.Incomplete)
	}
	return strings.TrimPrefix(out.Published.GetKey(), space_backup.IndexDir)
}

// runRestore runs fs restore with args into a new directory, and returns
// the directory, the command output and its error.
func runRestore(t *testing.T, args ...string) (string, string, error) {
	// Run the command through a CLI app, as the binary does.
	dest := filepath.Join(t.TempDir(), "restored")
	var out bytes.Buffer
	app := &cli.App{Name: "spacewave", Writer: &out, ErrWriter: &out, Commands: []*cli.Command{newFsRestoreCommand()}}
	argv := append([]string{"spacewave", "restore"}, args...)
	err := app.RunContext(t.Context(), append(argv, dest))
	return dest, out.String(), err
}

// readTree records each path below dir as a directory or its file bytes.
func readTree(t *testing.T, dir string) map[string]string {
	tree := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		// Record directories by name and regular files by bytes.
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			tree[filepath.ToSlash(rel)] = "dir"
		case d.Type().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			tree[filepath.ToSlash(rel)] = "file:" + string(data)
		default:
			tree[filepath.ToSlash(rel)] = "other:" + d.Type().String()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// requireSameTree fails unless got holds exactly the paths and bytes of want.
func requireSameTree(t *testing.T, want, got string) {
	t.Helper()
	wantTree, gotTree := readTree(t, want), readTree(t, got)
	for path, v := range wantTree {
		if gotTree[path] != v {
			t.Errorf("restored %s differs from the source", path)
		}
	}
	for path := range gotTree {
		if _, ok := wantTree[path]; !ok {
			t.Errorf("restored %s is not in the source", path)
		}
	}
}

// TestFsRestoreGdrive restores backups from a fake Drive with no daemon or
// local account: the newest and a named snapshot, unlocked with a PEM key
// and with the password, checking Git LFS objects and that the restore
// neither writes to nor deletes from the Drive.
func TestFsRestoreGdrive(t *testing.T) {
	// Back up the World twice, then forget every request the backup made.
	bk := newRestoreBackup(t)
	bk.drive.ResetCalls()
	t.Setenv(restoreGdriveTokenEnv, bk.oauth.RefreshToken())
	location := []string{"--gdrive-folder-id", bk.drive.RootID(), "--space", fsRestoreTestSpace, "--object", fsRestoreTestObject}

	// Restore the named older snapshot with the PEM key and verify its LFS
	// objects.
	dest, out, err := runRestore(t, append(location, "--identity", bk.pemFile, "--snapshot", bk.first, "--verify-lfs")...)
	if err != nil {
		t.Fatalf("restore %s: %v\n%s", bk.first, err, out)
	}
	requireSameTree(t, bk.firstDir, dest)
	if !strings.Contains(out, "verified 1 git lfs objects") || !strings.Contains(out, bk.first) {
		t.Fatalf("restore output: %q", out)
	}

	// Restore the newest snapshot with the account password.
	t.Setenv(restorePasswordEnv, fsRestoreTestPassword)
	dest, out, err = runRestore(t, append(location, "--identity", identityPassword)...)
	if err != nil {
		t.Fatalf("restore newest: %v\n%s", err, out)
	}
	requireSameTree(t, bk.secondDir, dest)
	if strings.Contains(out, bk.first) {
		t.Fatalf("restore chose the older snapshot: %q", out)
	}

	// Detect the tampered LFS object in the newest snapshot.
	dest, out, err = runRestore(t, append(location, "--identity", bk.pemFile, "--verify-lfs")...)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 restored git lfs objects do not match") {
		t.Fatalf("verify-lfs accepted a tampered object: %v\n%s", err, out)
	}
	tampered := lfsPath([]byte("lfs object two"))
	if !strings.Contains(out, "git lfs object "+tampered+": sha256 ") {
		t.Fatalf("verify-lfs output names no mismatch: %q", out)
	}
	requireSameTree(t, bk.secondDir, dest)

	// Refuse a wrong password and a snapshot that does not exist.
	t.Setenv(restorePasswordEnv, "wrong password")
	if _, _, err := runRestore(t, append(location, "--identity", identityPassword, "--snapshot", bk.first)...); err == nil || !strings.Contains(err.Error(), "password does not unlock") {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := runRestore(t, append(location, "--identity", bk.pemFile, "--snapshot", "00000000000000000099-01jzzzzzzzzzzzzzzzzzzzzzzz")...); err == nil {
		t.Fatal("restored a missing snapshot")
	}

	// Require that the restores wrote and deleted nothing on the Drive.
	if n := bk.drive.Count(gdrivetest.KindDelete); n != 0 {
		t.Fatalf("drive saw %d deletes", n)
	}
	if n := bk.drive.Count(gdrivetest.KindCreate, gdrivetest.KindMultipart, gdrivetest.KindResumable, gdrivetest.KindChunk, gdrivetest.KindUpdate); n != 0 {
		t.Fatalf("restore wrote %d times to the drive", n)
	}
}

// TestFsRestoreFlags checks that a restore needs exactly one location and
// one of --space or --prefix, and refuses an existing destination.
func TestFsRestoreFlags(t *testing.T) {
	// Refuse no location and two locations.
	pem := filepath.Join(t.TempDir(), "entity.pem")
	if err := os.WriteFile(pem, []byte("unused"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--space", fsRestoreTestSpace, "--object", fsRestoreTestObject, "--identity", pem}
	for _, extra := range [][]string{nil, {"--s3-bucket", "b", "--ftps-host", "h"}} {
		if _, _, err := runRestore(t, append(base, extra...)...); err == nil || !strings.Contains(err.Error(), "exactly one location") {
			t.Fatalf("locations %v: %v", extra, err)
		}
	}

	// Refuse both and neither of --space and --prefix.
	if _, _, err := runRestore(t, "--object", "o", "--identity", pem, "--s3-bucket", "b"); err == nil || !strings.Contains(err.Error(), "--space or --prefix") {
		t.Fatalf("no prefix: %v", err)
	}
	if _, _, err := runRestore(t, append(base, "--prefix", "p/", "--s3-bucket", "b")...); err == nil || !strings.Contains(err.Error(), "--space or --prefix") {
		t.Fatalf("two prefixes: %v", err)
	}

	// Refuse an SFTP location without its login file and root.
	if _, _, err := runRestore(t, append(base, "--sftp-host", "h")...); err == nil || !strings.Contains(err.Error(), "--sftp-host needs --sftp-netrc and --sftp-root") {
		t.Fatalf("sftp: %v", err)
	}

	// Refuse an existing destination.
	var out bytes.Buffer
	app := &cli.App{Name: "spacewave", Writer: &out, ErrWriter: &out, Commands: []*cli.Command{newFsRestoreCommand()}}
	if err := app.RunContext(t.Context(), append(append([]string{"spacewave", "restore"}, base...), "--s3-bucket", "b", t.TempDir())); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing destination: %v", err)
	}
}
