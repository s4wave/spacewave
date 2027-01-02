//go:build !js && !windows

package spacewave_cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/util/ulid"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	auth_password "github.com/s4wave/spacewave/auth/method/password"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	default_storage "github.com/s4wave/spacewave/bldr/storage/default"
	storage_native "github.com/s4wave/spacewave/bldr/storage/native"
	core_git "github.com/s4wave/spacewave/core/git"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	core_session "github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	_ "github.com/s4wave/spacewave/core/space/world/optypes/git"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

const (
	// spaceRestoreUnixFSKey is the UnixFS object key in the fixture Space.
	spaceRestoreUnixFSKey = "fs/docs"
	// spaceRestoreGitKey is the Git repo object key in the fixture Space.
	spaceRestoreGitKey = "repos/app"
	// spaceRestoreSecretKey is the Secret object key in the fixture Space.
	spaceRestoreSecretKey = "secrets/api-token"
	// spaceRestorePassword is the account password sealing the fixture backup.
	spaceRestorePassword = "timber lantern cobalt harbor" //nolint:gosec // test fixture password.
)

// spaceRestoreFixture holds a backed-up Space on a fake Google Drive server
// together with both PEM and password credentials and expected fixture values.
type spaceRestoreFixture struct {
	// drive is the fake Google Drive server storing the backup.
	drive *gdrivetest.Server
	// oauth is the fake OAuth server paired with drive.
	oauth *gdrivetest.OAuthServer
	// spaceID is the source Space ID in the backup.
	spaceID string
	// pemFile is the entity PEM key file able to unseal the backup.
	pemFile string
	// noteBytes is the expected content of docs/hello.txt.
	noteBytes []byte
	// commitHash is the expected HEAD commit hash of the Git repo.
	commitHash plumbing.Hash
	// secretValue is the expected decrypted Secret payload bytes.
	secretValue []byte
	// origSecretSOID is the original nested SharedObject ID of the Secret.
	origSecretSOID string
}

// newSpaceRestoreFixture creates a disk-backed Space containing UnixFS files, a
// Git repository, and a Secret, backs it up to gdrivetest.Server sealed to both
// a PEM entity key and a password, and deletes the source state directory.
func newSpaceRestoreFixture(t *testing.T) *spaceRestoreFixture {
	// Boot an isolated s4db-backed local account in a temporary directory.
	t.Helper()
	ctx := t.Context()
	srcState := filepath.Join(t.TempDir(), "src-state")
	if err := os.MkdirAll(srcState, 0o700); err != nil {
		t.Fatal(err)
	}
	tb, err := testbed.Default(ctx, testbed.WithStorages(storage_native.NewS4db(false, srcState)))
	if err != nil {
		t.Fatal(err)
	}
	tb.Logger.Logger.SetLevel(logrus.WarnLevel)
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	_, spaceSoRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		tb.Release()
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: provider_local.ProviderID,
		PeerId:     tb.Volume.GetPeerID().String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		spaceSoRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	provIface, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, provider_local.ProviderID, false, nil)
	if err != nil {
		provCtrlRef.Release()
		spaceSoRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	localProv := provIface.(*provider_local.Provider)
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		spaceSoRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		spaceSoRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, accIface)
	if err != nil {
		accRel()
		provRef.Release()
		provCtrlRef.Release()
		spaceSoRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	releaseSource := func() {
		accRel()
		provRef.Release()
		provCtrlRef.Release()
		spaceSoRef.Release()
		tb.Release()
	}

	// Create the fixture Space and mount its World engine.
	spaceMeta, err := space.NewSharedObjectMeta("Backup Source Space")
	if err != nil {
		releaseSource()
		t.Fatal(err)
	}
	spaceID := ulid.NewULID()
	spaceRef, err := soFeature.CreateSharedObject(ctx, spaceID, spaceMeta, sobject.OwnerTypeAccount, accountID)
	if err != nil {
		releaseSource()
		t.Fatal(err)
	}
	mounted, mountRef, err := space.ExMountSpaceSoBody(ctx, tb.Bus, spaceRef, false, nil)
	if err != nil {
		releaseSource()
		t.Fatal(err)
	}
	body := mounted.GetSharedObjectBody()
	engine := body.GetWorldEngine()
	ws := world.NewEngineWorldState(engine, true)

	// Populate a UnixFS directory with a file.
	noteBytes := []byte("space backup restore cli unixfs content\n")
	ts := time.Unix(1700000000, 0)
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", spaceRestoreUnixFSKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, ts); err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	writer, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, tb.Logger, ws, spaceRestoreUnixFSKey, unixfs_world.FSType_FSType_FS_NODE, "")
	fsHandle, err := unixfs.NewFSHandle(writer)
	if err != nil {
		writer.Release()
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	err = unixfs_sync.SyncFromFS(ctx, fsHandle, fstest.MapFS{
		"hello.txt": &fstest.MapFile{Data: noteBytes, Mode: 0o644, ModTime: ts},
	}, unixfs_sync.DeleteMode_DeleteMode_NONE, nil)
	fsHandle.Release()
	writer.Release()
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatalf("SyncFromFS: %v", err)
	}

	// Import a real Git repository into the fixture Space World.
	srcRepoDir := filepath.Join(t.TempDir(), "src-git")
	srcRepo, err := git.PlainInit(srcRepoDir, false)
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcRepoDir, "README.md"), []byte("# restored repo\n"), 0o644); err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	wt, err := srcRepo.Worktree()
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	if _, err := wt.Add("README.md"); err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	commitHash, err := wt.Commit("initial commit", &git.CommitOptions{
		Author: &object.Signature{Name: "Tester", Email: "tester@example.com", When: time.Unix(1700000100, 0)},
	})
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	repoRef, _, _, err := core_git.ImportLocalRepoToRef(ctx, ws, srcRepoDir)
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatalf("ImportLocalRepoToRef: %v", err)
	}
	gitTx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	gitObj, err := gitTx.CreateObject(ctx, spaceRestoreGitKey, repoRef)
	world.ReleaseObjectState(gitObj)
	if err != nil {
		gitTx.Discard()
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, gitTx, spaceRestoreGitKey, git_block.RepoTypeID); err != nil {
		gitTx.Discard()
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	if err := gitTx.Commit(ctx); err != nil {
		gitTx.Discard()
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}

	// Create a sealed Secret in a nested SharedObject.
	secretValue := []byte("super-secret-api-token-value")
	createdSecret, err := s4wave_secret.CreateSecret(ctx, tb.Bus, soFeature, engine, s4wave_secret.CreateSecretOptions{
		ObjectKey:   spaceRestoreSecretKey,
		SpaceID:     spaceID,
		DisplayName: "API Token",
		Kind:        "api_token",
		ContentType: "text/plain",
		Value:       secretValue,
		Timestamp:   time.Unix(1700000200, 0),
	})
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatalf("CreateSecret: %v", err)
	}

	// Wait for the World backup checkpoint to cover all writes.
	if _, err := engine.Sync(ctx); err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	targetSeq, err := engine.GetSeqno(ctx)
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	var head *space_world.BackupHead
	if err := world.AccessEngine(ctx, engine, func(ctx context.Context, eng world.Engine) error {
		be := eng.(space_world.BackupEngine)
		for {
			h, wait := be.GetBackupHead()
			if h != nil && h.Seqno >= targetSeq {
				head = h
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wait:
			}
		}
	}); err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatalf("wait for backup head: %v", err)
	}

	// Collect authorized Secrets and derive PEM + password recipients.
	rtx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	collectedSecrets, skippedSecrets, err := space_backup.CollectSpaceSecrets(ctx, tb.Bus, rtx)
	rtx.Discard()
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatalf("CollectSpaceSecrets: %v", err)
	}
	pemPriv, pemPub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	pemData, err := keypem.MarshalPrivKeyPem(pemPriv)
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	pemFile := filepath.Join(t.TempDir(), "entity.pem")
	if err := os.WriteFile(pemFile, pemData, 0o600); err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	recipients := []crypto.PubKey{pemPub}
	for priv, err := range auth_password.KeysWithUsernamePassword(accountID, []byte(spaceRestorePassword)) {
		if err != nil {
			mountRef.Release()
			releaseSource()
			t.Fatal(err)
		}
		recipients = append(recipients, priv.GetPublic())
	}

	// Run one backup pass to a fake Google Drive server.
	driveSrv := gdrivetest.New(t)
	oauthSrv := useRestoreDrive(t, driveSrv)
	driveClient, err := block_store_gdrive.NewClient(block_store_gdrive.Config{
		RootFolderID: driveSrv.RootID(),
		Endpoint:     driveSrv.URL(),
		HTTPClient:   driveSrv.HTTPClient(),
		MinBackoff:   time.Millisecond,
		MaxBackoff:   4 * time.Millisecond,
		MaxAttempts:  3,
	})
	if err != nil {
		mountRef.Release()
		releaseSource()
		t.Fatal(err)
	}
	prefix := space_backup.SpacePrefix(spaceID)
	pass := &space_backup.Pass{
		Log: tb.Logger,
		Snapshot: &space_backup.Snapshot{
			World:          &s4wave_world.WorldRootSnapshot{RootRef: head.World, Seqno: head.Seqno},
			RetainedRoots:  head.Retained,
			Secrets:        collectedSecrets,
			SkippedSecrets: skippedSecrets,
		},
		Source:            body.GetSharedObject().GetBlockStore(),
		Local:             kvtx_inmem.NewStore(),
		Destination:       "gdrive/" + driveSrv.RootID() + "/" + spaceID,
		Prefix:            prefix,
		RootTypes:         space_world_optypes.BlockConstructors(ctx),
		ProviderAccountID: accountID,
		EntityID:          accountID,
		Recipients:        recipients,
		Open: func(_ context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
			store := block_store_s3.NewPackStore(tb.Logger, driveClient, "", prefix, &block_store_s3.PackStoreOptions{
				KeepPacks:  true,
				SoleWriter: true,
				Index:      index,
			})
			return store, driveClient, store.Close, nil
		},
	}
	out, err := pass.Run(ctx, nil)
	mountRef.Release()
	releaseSource()
	if err != nil {
		t.Fatalf("backup pass: %v", err)
	}
	if out.Published == nil || out.Incomplete != nil {
		t.Fatalf("unexpected backup pass outcome: %+v", out)
	}

	// Remove the original state directory to prove restore is cold-start.
	if err := os.RemoveAll(srcState); err != nil {
		t.Fatalf("remove source state: %v", err)
	}
	return &spaceRestoreFixture{
		drive:          driveSrv,
		oauth:          oauthSrv,
		spaceID:        spaceID,
		pemFile:        pemFile,
		noteBytes:      noteBytes,
		commitHash:     commitHash,
		secretValue:    secretValue,
		origSecretSOID: createdSecret.GetNestedSharedObjectId(),
	}
}

// runSpaceBackupRestoreCLI invokes `spacewave space backup restore` with args
// and captures stdout.
func runSpaceBackupRestoreCLI(t *testing.T, cliArgs ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	app := &cli.App{
		Name:   "spacewave",
		Writer: &buf,
		Commands: []*cli.Command{
			newSpaceCommand(nil),
		},
	}
	argv := append([]string{"spacewave", "space", "backup", "restore"}, cliArgs...)
	err := app.RunContext(t.Context(), argv)
	return buf.String(), err
}

// verifyRestoredStatePath reopens statePath with a fresh CLI bus, verifies
// Session 1 and the restored Space exist, and checks UnixFS bytes, Git repo
// HEAD, and Secret decryption (or absence when expectSecret is false).
func verifyRestoredStatePath(
	t *testing.T,
	statePath string,
	wantSpaceID string,
	wantSpaceName string,
	fx *spaceRestoreFixture,
	expectSecret bool,
) {
	// Open statePath cleanly using the same native bus layout as serve.
	t.Helper()
	ctx := t.Context()
	le := quietRestoreLogger()
	cliBus, err := cli_entrypoint.BuildCliBus(ctx, le, projectID, statePath, nil)
	if err != nil {
		t.Fatalf("reopen restored state path: %v", err)
	}
	defer cliBus.Release()
	b := cliBus.GetBus()
	cliBus.RegisterFactories(func(b bus.Bus) []controller.Factory {
		return []controller.Factory{
			session_controller.NewFactory(b),
			provider_local.NewFactory(b),
			space_sobject.NewFactory(b),
			space_world_optypes.NewFactory(b),
		}
	})
	for _, conf := range []config.Config{
		&session_controller.Config{VolumeId: cliBus.GetVolume().GetID()},
		&space_sobject.Config{},
		&provider_local.Config{
			ProviderId: provider_local.ProviderID,
			PeerId:     cliBus.GetVolume().GetPeerID().String(),
			StorageId:  default_storage.StorageID,
		},
	} {
		_, ref, err := b.AddDirective(ctx, resolver.NewLoadControllerWithConfig(conf), nil)
		if err != nil {
			t.Fatalf("start controller on reopened state path: %v", err)
		}
		defer ref.Release()
	}

	// Confirm Session 1 was registered in the Session catalog for the local account.
	sessionCtrl, sessCtrlRef, err := core_session.ExLookupSessionController(ctx, b, "", false, nil)
	if err != nil {
		t.Fatalf("lookup session controller: %v", err)
	}
	defer sessCtrlRef.Release()
	entries, err := sessionCtrl.ListSessions(ctx)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 registered session, got %d", len(entries))
	}
	accountID := entries[0].GetSessionRef().GetProviderResourceRef().GetProviderAccountId()

	// Access the local provider account and mount the restored Space.
	provIface, provRef, err := provider.ExLookupProvider(ctx, b, provider_local.ProviderID, false, nil)
	if err != nil {
		t.Fatalf("lookup local provider: %v", err)
	}
	defer provRef.Release()
	localProv := provIface.(*provider_local.Provider)
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		t.Fatalf("access local account: %v", err)
	}
	defer accRel()
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, accIface)
	if err != nil {
		t.Fatalf("get shared object provider feature: %v", err)
	}
	listCtr, listRel, err := soFeature.AccessSharedObjectList(ctx, nil)
	if err != nil {
		t.Fatalf("access shared object list: %v", err)
	}
	soList, err := sobject.WaitConfirmedSharedObjectList(ctx, listCtr)
	listRel()
	if err != nil {
		t.Fatalf("wait shared object list: %v", err)
	}

	// Find the restored Space in the local account catalog and verify its name.
	var soEntry *sobject.SharedObjectListEntry
	for _, e := range soList.GetSharedObjects() {
		if e.GetRef().GetProviderResourceRef().GetId() == wantSpaceID {
			soEntry = e
			break
		}
	}
	if soEntry == nil {
		t.Fatalf("restored space %s not found in account shared object list", wantSpaceID)
	}
	var gotMeta space.SpaceSoMeta
	if err := gotMeta.UnmarshalVT(soEntry.GetMeta().GetBodyMeta()); err != nil {
		t.Fatalf("unmarshal restored space meta: %v", err)
	}
	if gotName := gotMeta.GetName(); gotName != wantSpaceName {
		t.Fatalf("restored space name = %q, want %q", gotName, wantSpaceName)
	}
	mounted, mountRef, err := space.ExMountSpaceSoBody(ctx, b, soEntry.GetRef(), false, nil)
	if err != nil {
		t.Fatalf("mount restored space %s: %v", wantSpaceID, err)
	}
	defer mountRef.Release()
	engine := mounted.GetSharedObjectBody().GetWorldEngine()

	// Verify the restored UnixFS file bytes match byte-for-byte.
	verifyDir := filepath.Join(t.TempDir(), "verify-fs")
	rtx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := unixfs_world.BuildFSFromUnixfsRef(ctx, le, rtx, "", &unixfs_world.UnixfsRef{ObjectKey: spaceRestoreUnixFSKey}, false, false, time.Time{})
	if err != nil {
		rtx.Discard()
		t.Fatalf("open restored unixfs object: %v", err)
	}
	if err := unixfs_sync.Sync(ctx, verifyDir, handle, unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		handle.Release()
		rtx.Discard()
		t.Fatalf("sync restored unixfs object: %v", err)
	}
	handle.Release()
	gotNotes, err := os.ReadFile(filepath.Join(verifyDir, "hello.txt"))
	if err != nil || !bytes.Equal(gotNotes, fx.noteBytes) {
		rtx.Discard()
		t.Fatalf("restored unixfs bytes mismatch: err=%v got=%q", err, gotNotes)
	}

	// Verify the restored Git repository object exists and resolves HEAD.
	gitObj, found, err := rtx.GetObject(ctx, spaceRestoreGitKey)
	if err != nil || !found {
		rtx.Discard()
		t.Fatalf("restored git repo missing: found=%v err=%v", found, err)
	}
	gitRef, _, err := gitObj.GetRootRef(ctx)
	world.ReleaseObjectState(gitObj)
	if err != nil {
		rtx.Discard()
		t.Fatal(err)
	}
	if err := git_world.ReadRepo(ctx, rtx.AccessWorldState, gitRef, func(repo *git.Repository) error {
		head, err := repo.Head()
		if err != nil {
			return err
		}
		if head.Hash() != fx.commitHash {
			t.Fatalf("restored git HEAD = %s, want %s", head.Hash(), fx.commitHash)
		}
		return nil
	}); err != nil {
		rtx.Discard()
		t.Fatalf("read restored git repo: %v", err)
	}

	// Verify the restored Secret decrypts cleanly or was skipped when requested.
	secrets, skipped, err := space_backup.CollectSpaceSecrets(ctx, b, rtx)
	rtx.Discard()
	if err != nil {
		t.Fatalf("collect secrets on restored space: %v", err)
	}
	if !expectSecret {
		if len(secrets) != 0 {
			t.Fatalf("expected 0 secrets with --skip-secrets, got %d", len(secrets))
		}
		return
	}
	if len(secrets) != 1 || len(skipped) != 0 {
		t.Fatalf("restored secrets=%d skipped=%d, want 1 and 0", len(secrets), len(skipped))
	}
	if secrets[0].GetObjectKey() != spaceRestoreSecretKey {
		t.Fatalf("restored secret key = %q, want %q", secrets[0].GetObjectKey(), spaceRestoreSecretKey)
	}
	if secrets[0].GetNestedSharedObjectId() == fx.origSecretSOID {
		t.Fatal("restored secret must use a fresh nested SharedObject ID")
	}
	if !bytes.Equal(secrets[0].GetPayload().GetValue(), fx.secretValue) {
		t.Fatalf("restored secret value = %q, want %q", secrets[0].GetPayload().GetValue(), fx.secretValue)
	}
}

// assertDriveReadOnly fails if driveSrv recorded any write or delete calls.
func assertDriveReadOnly(t *testing.T, driveSrv *gdrivetest.Server) {
	t.Helper()
	if n := driveSrv.Count(gdrivetest.KindDelete); n != 0 {
		t.Fatalf("restore deleted %d Drive objects", n)
	}
	if n := driveSrv.Count(
		gdrivetest.KindCreate,
		gdrivetest.KindMultipart,
		gdrivetest.KindResumable,
		gdrivetest.KindChunk,
		gdrivetest.KindUpdate,
	); n != 0 {
		t.Fatalf("restore wrote %d Drive objects", n)
	}
}

// parseFieldValue extracts the value of a "Label:   value" line from text output.
func parseFieldValue(output, label string) string {
	prefix := label + ":"
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

// TestSpaceBackupRestore exercises `spacewave space backup restore` end to end:
// dry-run on an empty state path, full restore with --identity password, full
// restore with --identity <pem> and JSON output, and --skip-secrets with YAML
// output, verifying 0 writes and 0 deletes on Google Drive throughout.
func TestSpaceBackupRestore(t *testing.T) {
	// Build a backed-up fixture Space on gdrivetest.Server and set Drive token.
	fx := newSpaceRestoreFixture(t)
	t.Setenv(restoreGdriveTokenEnv, fx.oauth.RefreshToken())
	t.Setenv(restorePasswordEnv, spaceRestorePassword)

	// Step 1: Run --dry-run against a brand-new empty state-path and verify zero mutations.
	dryState := t.TempDir()
	fx.drive.ResetCalls()
	dryOut, err := runSpaceBackupRestoreCLI(
		t,
		"--state-path", dryState,
		"--space", fx.spaceID,
		"--gdrive-folder-id", fx.drive.RootID(),
		"--identity", identityPassword,
		"--dry-run",
	)
	if err != nil {
		t.Fatalf("dry-run restore: %v\noutput:\n%s", err, dryOut)
	}
	assertDriveReadOnly(t, fx.drive)
	entries, err := os.ReadDir(dryState)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("dry-run mutated state-path: found %d entries", len(entries))
	}
	if !strings.Contains(dryOut, "dry-run") || parseFieldValue(dryOut, "Sealed Secrets") != "1" {
		t.Fatalf("unexpected dry-run output:\n%s", dryOut)
	}

	// Step 2: Run full restore into an empty state-path using --identity password.
	pwState := t.TempDir()
	fx.drive.ResetCalls()
	pwOut, err := runSpaceBackupRestoreCLI(
		t,
		"--state-path", pwState,
		"--space", fx.spaceID,
		"--gdrive-folder-id", fx.drive.RootID(),
		"--identity", identityPassword,
	)
	if err != nil {
		t.Fatalf("password restore: %v\noutput:\n%s", err, pwOut)
	}
	assertDriveReadOnly(t, fx.drive)
	pwSpaceID := parseFieldValue(pwOut, "Space ID")
	if pwSpaceID == "" || pwSpaceID == fx.spaceID {
		t.Fatalf("expected fresh Space ID distinct from %s, got output:\n%s", fx.spaceID, pwOut)
	}
	wantDefaultName := "restored-" + fx.spaceID
	if gotName := parseFieldValue(pwOut, "Space Name"); gotName != wantDefaultName {
		t.Fatalf("Space Name = %q, want %q", gotName, wantDefaultName)
	}
	if !strings.Contains(pwOut, "--state-path "+pwState) {
		t.Fatalf("expected next-step hint with --state-path in output:\n%s", pwOut)
	}
	verifyRestoredStatePath(t, pwState, pwSpaceID, wantDefaultName, fx, true)

	// Step 3: Run full restore into another empty state-path using --identity <pem> and --output json.
	pemState := t.TempDir()
	fx.drive.ResetCalls()
	pemOut, err := runSpaceBackupRestoreCLI(
		t,
		"--state-path", pemState,
		"--name", "Recovered From PEM",
		"--space", fx.spaceID,
		"--gdrive-folder-id", fx.drive.RootID(),
		"--identity", fx.pemFile,
		"--output", "json",
	)
	if err != nil {
		t.Fatalf("pem restore: %v\noutput:\n%s", err, pemOut)
	}
	assertDriveReadOnly(t, fx.drive)
	if !strings.Contains(pemOut, `"space_name":"Recovered From PEM"`) || !strings.Contains(pemOut, `"secrets_restored":1`) {
		t.Fatalf("unexpected json output:\n%s", pemOut)
	}
	// Extract space_id from JSON without importing encoding/json.
	idx := strings.Index(pemOut, `"space_id":"`)
	if idx < 0 {
		t.Fatalf("missing space_id in json output:\n%s", pemOut)
	}
	rest := pemOut[idx+len(`"space_id":"`):]
	pemSpaceID := rest[:strings.IndexByte(rest, '"')]
	verifyRestoredStatePath(t, pemState, pemSpaceID, "Recovered From PEM", fx, true)

	// Step 4: Run restore with --skip-secrets and --output yaml.
	skipState := t.TempDir()
	fx.drive.ResetCalls()
	skipOut, err := runSpaceBackupRestoreCLI(
		t,
		"--state-path", skipState,
		"--name", "No Secrets Space",
		"--space", fx.spaceID,
		"--gdrive-folder-id", fx.drive.RootID(),
		"--identity", fx.pemFile,
		"--skip-secrets",
		"--output", "yaml",
	)
	if err != nil {
		t.Fatalf("skip-secrets restore: %v\noutput:\n%s", err, skipOut)
	}
	assertDriveReadOnly(t, fx.drive)
	if !strings.Contains(skipOut, "skip_secrets: true") || !strings.Contains(skipOut, "secrets_restored: 0") {
		t.Fatalf("unexpected yaml output:\n%s", skipOut)
	}
	skipSpaceID := parseFieldValue(skipOut, "space_id")
	if skipSpaceID == "" {
		t.Fatalf("missing space_id in yaml output:\n%s", skipOut)
	}
	verifyRestoredStatePath(t, skipState, skipSpaceID, "No Secrets Space", fx, false)
}
