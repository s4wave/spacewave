//go:build !js && !windows

package space_backup_restore_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/ulid"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	auth_password "github.com/s4wave/spacewave/auth/method/password"
	storage_native "github.com/s4wave/spacewave/bldr/storage/native"
	core_git "github.com/s4wave/spacewave/core/git"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	_ "github.com/s4wave/spacewave/core/space/world/optypes/git"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// coldStartEnv holds one live disk-backed local provider state root.
type coldStartEnv struct {
	// tb is the disk-backed Spacewave testbed.
	tb *testbed.Testbed
	// prov is the local provider controller.
	prov *provider_local.Provider
	// accountID is the local account ID.
	accountID string
	// soProvider creates and mounts SharedObjects in this account.
	soProvider sobject.SharedObjectProvider
	// release closes the account, provider, and testbed.
	release func()
}

// startColdStartEnv boots a fresh s4db-backed local account in stateDir.
func startColdStartEnv(ctx context.Context, t *testing.T, stateDir string) *coldStartEnv {
	// Start the s4db-backed testbed in stateDir.
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tb, err := testbed.Default(ctx, testbed.WithStorages(storage_native.NewS4db(false, stateDir)))
	if err != nil {
		t.Fatal(err)
	}
	tb.Logger.Logger.SetLevel(logrus.WarnLevel)
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	_, spaceSoCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		tb.Release()
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		tb.Release()
		t.Fatal(err)
	}
	provIface, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, "local", false, nil)
	if err != nil {
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	localProv := provIface.(*provider_local.Provider)

	// Create a local account and obtain its SharedObjectProvider feature.
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, accIface)
	if err != nil {
		accRel()
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	return &coldStartEnv{
		tb:         tb,
		prov:       localProv,
		accountID:  accountID,
		soProvider: soFeature,
		release: func() {
			accRel()
			provRef.Release()
			provCtrlRef.Release()
			spaceSoCtrlRef.Release()
			tb.Release()
		},
	}
}

// TestColdStartBackupRestoreAndRehydrate verifies the full disaster-recovery
// lifecycle with -race:
//  1. Populate a real disk-backed Space containing UnixFS files (permissions,
//     verbatim symlinks, and extended attributes), a real git/repo, and an
//     ssh_private_key Secret.
//  2. Back up to a fake Google Drive object store sealed to an scrypt recovery
//     phrase.
//  3. Shut down and delete the entire original state root directory.
//  4. Restore onto a blank machine using ONLY the recovery phrase and Drive
//     access, verifying byte-exact files, permissions, symlinks, xattrs,
//     git fsck --full --strict, and identical Secret decryption.
//  5. Rehydrate a fresh writable Space on a brand-new blank state root, verify
//     all restored objects and re-created Secrets, accept new writes, and run
//     a new backup pass cleanly.
func TestColdStartBackupRestoreAndRehydrate(t *testing.T) {
	ctx := t.Context()
	const recoveryPhrase = "timber lantern cobalt harbor velvet compass"
	sshKeyMaterial := []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAACm1hYy1iYWNrdXAtcDM=\n-----END OPENSSH PRIVATE KEY-----\n")

	// Step 1: Boot state root 1 and create a real Space with UnixFS, git/repo, and Secret.
	stateRoot1 := filepath.Join(t.TempDir(), "state-root-1")
	env1 := startColdStartEnv(ctx, t, stateRoot1)
	env1Released := false
	t.Cleanup(func() {
		if !env1Released {
			env1.release()
		}
	})

	spaceMeta, err := space.NewSharedObjectMeta("Mac Backup Source")
	if err != nil {
		t.Fatal(err)
	}
	spaceID1 := ulid.NewULID()
	spaceRef1, err := env1.soProvider.CreateSharedObject(ctx, spaceID1, spaceMeta, sobject.OwnerTypeAccount, env1.accountID)
	if err != nil {
		t.Fatal(err)
	}
	mounted1, mountRef1, err := space.ExMountSpaceSoBody(ctx, env1.tb.Bus, spaceRef1, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	body1 := mounted1.GetSharedObjectBody()
	engine1 := body1.GetWorldEngine()
	ws1 := world.NewEngineWorldState(engine1, true)

	// Populate a UnixFS tree containing a regular file, executable script, symlink, and xattr.
	const unixfsKey = "fs/personal"
	ts := time.Unix(1700000000, 0)
	if _, _, err := unixfs_world.FsInit(ctx, ws1, "", unixfsKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, ts); err != nil {
		t.Fatal(err)
	}
	noteBytes := []byte("mac backup phase 3 personal notes\n")
	scriptBytes := []byte("#!/bin/sh\necho restored\n")
	writer, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, env1.tb.Logger, ws1, unixfsKey, unixfs_world.FSType_FSType_FS_NODE, "")
	fsHandle, err := unixfs.NewFSHandle(writer)
	if err != nil {
		writer.Release()
		t.Fatal(err)
	}
	err = unixfs_sync.SyncFromFS(ctx, fsHandle, fstest.MapFS{
		"docs":           &fstest.MapFile{Mode: os.ModeDir | 0o755, ModTime: ts},
		"bin":            &fstest.MapFile{Mode: os.ModeDir | 0o755, ModTime: ts},
		"docs/notes.txt": &fstest.MapFile{Data: noteBytes, Mode: 0o640, ModTime: ts},
		"bin/run.sh":     &fstest.MapFile{Data: scriptBytes, Mode: 0o755, ModTime: ts},
	}, unixfs_sync.DeleteMode_DeleteMode_NONE, nil)
	fsHandle.Release()
	writer.Release()
	if err != nil {
		t.Fatalf("SyncFromFS: %v", err)
	}

	// Attach a non-ephemeral user.* xattr on docs/notes.txt and a relative symlink bin/notes-link.
	const xattrName = "user.macbackup.tag"
	xattrVal := []byte("important-personal")
	wtx, err := engine1.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	objState, found, err := wtx.GetObject(ctx, unixfsKey)
	if err != nil || !found {
		wtx.Discard()
		t.Fatalf("get unixfs object: found=%v err=%v", found, err)
	}
	_, _, err = world.AccessObjectState(ctx, objState, true, func(bcs *block.Cursor) error {
		rootTree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if err != nil {
			return err
		}
		docsTree, _, err := rootTree.LookupFollowDirent("docs")
		if err != nil {
			return err
		}
		noteTree, _, err := docsTree.LookupFollowDirent("notes.txt")
		if err != nil {
			return err
		}
		noteTree.SetXattr(xattrName, xattrVal)
		binTree, _, err := rootTree.LookupFollowDirent("bin")
		if err != nil {
			return err
		}
		if _, err := binTree.Symlink(true, "notes-link", unixfs_block.NewFSSymlink(unixfs_block.NewFSPath([]string{"..", "docs", "notes.txt"}, false)), timestamppb.New(ts)); err != nil {
			return err
		}
		return nil
	})
	world.ReleaseObjectState(objState)
	if err != nil {
		wtx.Discard()
		t.Fatalf("set xattr and symlink on unixfs node: %v", err)
	}
	if err := wtx.Commit(ctx); err != nil {
		wtx.Discard()
		t.Fatal(err)
	}

	// Create a real local Git repository and import it into the Space World as git/repo.
	const gitKey = "repos/dotfiles"
	srcRepoDir := filepath.Join(t.TempDir(), "src-git-repo")
	srcRepo, err := git.PlainInit(srcRepoDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcRepoDir, "zshrc"), []byte("export EDITOR=nvim\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := srcRepo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("zshrc"); err != nil {
		t.Fatal(err)
	}
	commitHash, err := wt.Commit("initial dotfiles commit", &git.CommitOptions{
		Author: &object.Signature{Name: "Test User", Email: "test@example.com", When: time.Unix(1700000200, 0)},
	})
	if err != nil {
		t.Fatal(err)
	}
	repoRef, _, _, err := core_git.ImportLocalRepoToRef(ctx, ws1, srcRepoDir)
	if err != nil {
		t.Fatalf("ImportLocalRepoToRef: %v", err)
	}
	gitTx, err := engine1.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	gitObj, err := gitTx.CreateObject(ctx, gitKey, repoRef)
	world.ReleaseObjectState(gitObj)
	if err != nil {
		gitTx.Discard()
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, gitTx, gitKey, git_block.RepoTypeID); err != nil {
		gitTx.Discard()
		t.Fatal(err)
	}
	if err := gitTx.Commit(ctx); err != nil {
		gitTx.Discard()
		t.Fatal(err)
	}

	// Create a real spacewave/secret nested SharedObject holding an ssh_private_key.
	const secretKey = "secrets/ssh/personal"
	createdSecret, err := s4wave_secret.CreateSecret(ctx, env1.tb.Bus, env1.soProvider, engine1, s4wave_secret.CreateSecretOptions{
		ObjectKey:   secretKey,
		SpaceID:     spaceID1,
		DisplayName: "Personal SSH Key",
		Kind:        s4wave_secret.SecretKindSSHPrivateKey,
		ContentType: s4wave_secret.SSHPrivateKeyContentType,
		Value:       sshKeyMaterial,
		Timestamp:   time.Unix(1700000300, 0),
	})
	if err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}

	// Wait for the Space's World checkpoint to cover all writes and obtain BackupHead.
	if _, err := engine1.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	targetSeq, err := engine1.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var head1 *space_world.BackupHead
	if err := world.AccessEngine(ctx, engine1, func(ctx context.Context, eng world.Engine) error {
		be := eng.(space_world.BackupEngine)
		for {
			h, wait := be.GetBackupHead()
			if h != nil && h.Seqno >= targetSeq {
				head1 = h
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wait:
			}
		}
	}); err != nil {
		t.Fatalf("wait for backup head: %v", err)
	}

	// Collect authorized Secrets from the checkpointed World root.
	rtx1, err := engine1.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	collectedSecrets, skippedSecrets, err := space_backup.CollectSpaceSecrets(ctx, env1.tb.Bus, rtx1)
	rtx1.Discard()
	if err != nil {
		t.Fatalf("CollectSpaceSecrets: %v", err)
	}
	if len(collectedSecrets) != 1 || len(skippedSecrets) != 0 {
		t.Fatalf("collected=%d skipped=%d, want 1 and 0", len(collectedSecrets), len(skippedSecrets))
	}

	// Derive the scrypt recovery keypair from recoveryPhrase (matching local account derivation).
	var recoveryPubs []crypto.PubKey
	for priv, err := range auth_password.KeysWithUsernamePassword(env1.accountID, []byte(recoveryPhrase)) {
		if err != nil {
			t.Fatal(err)
		}
		recoveryPubs = append(recoveryPubs, priv.GetPublic())
	}

	// Step 2: Run space_backup.Pass to a fake Google Drive server.
	driveSrv := gdrivetest.New(t)
	driveClient := newDriveClient(t, driveSrv, nil)
	backupLocal := kvtx_inmem.NewStore()
	prefix := space_backup.SpacePrefix(spaceID1)
	pass := &space_backup.Pass{
		Log: env1.tb.Logger,
		Snapshot: &space_backup.Snapshot{
			World:          &s4wave_world.WorldRootSnapshot{RootRef: head1.World, Seqno: head1.Seqno},
			RetainedRoots:  head1.Retained,
			Secrets:        collectedSecrets,
			SkippedSecrets: skippedSecrets,
		},
		Source:            body1.GetSharedObject().GetBlockStore(),
		Local:             backupLocal,
		Destination:       "gdrive/" + driveSrv.RootID() + "/" + spaceID1,
		Prefix:            prefix,
		RootTypes:         optypes.BlockConstructors(ctx),
		ProviderAccountID: env1.accountID,
		EntityID:          env1.accountID,
		Recipients:        recoveryPubs,
		Open: func(_ context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
			store := block_store_s3.NewPackStore(env1.tb.Logger, driveClient, "", prefix, &block_store_s3.PackStoreOptions{
				KeepPacks:  true,
				SoleWriter: true,
				Index:      index,
			})
			return store, driveClient, store.Close, nil
		},
	}
	out, err := pass.Run(ctx, nil)
	if err != nil {
		t.Fatalf("backup pass: %v", err)
	}
	if out.Published == nil || out.Incomplete != nil {
		t.Fatalf("unexpected backup outcome: %+v", out)
	}

	// Step 3: Release and DELETE the entire original local state root directory.
	mountRef1.Release()
	env1.release()
	env1Released = true
	if err := os.RemoveAll(stateRoot1); err != nil {
		t.Fatalf("delete original state root: %v", err)
	}
	if _, err := os.Stat(stateRoot1); !os.IsNotExist(err) {
		t.Fatalf("original state root still exists: %v", err)
	}

	// Step 4: Mount and restore on a blank machine using ONLY the scrypt recovery phrase.
	driveSrv.ResetCalls()
	restoreClient := newDriveClient(t, driveSrv, nil)
	mounted, err := space_backup_restore.Mount(ctx, env1.tb.Logger, restoreClient, "", prefix, "", func(index *space_backup.Index) (*space_backup.Snapshot, error) {
		return space_backup.UnsealWithPassword(index, []byte(recoveryPhrase))
	})
	if err != nil {
		t.Fatalf("Mount with recovery phrase: %v", err)
	}
	defer func() {
		if err := mounted.Close(); err != nil {
			t.Errorf("close mounted backup: %v", err)
		}
	}()

	restoreDir := filepath.Join(t.TempDir(), "restored")
	var decryptedSecret []byte
	opts := space_backup_restore.DefaultRestoreOptions()
	opts.OnSecret = func(entry *space_backup.SecretBackupEntry) error {
		if entry.GetObjectKey() == secretKey {
			decryptedSecret = bytes.Clone(entry.GetPayload().GetValue())
		}
		return nil
	}
	res, err := mounted.RestoreAll(ctx, restoreDir, opts)
	if err != nil {
		t.Fatalf("RestoreAll: %v", err)
	}

	// Verify restored UnixFS regular files, permissions, verbatim symlink, and xattr.
	fsDir := res.UnixFS[unixfsKey]
	if fsDir == "" {
		t.Fatalf("missing restored unixfs path for %s", unixfsKey)
	}
	gotNotes, err := os.ReadFile(filepath.Join(fsDir, "docs/notes.txt"))
	if err != nil || !bytes.Equal(gotNotes, noteBytes) {
		t.Fatalf("restored notes mismatch: err=%v got=%q", err, gotNotes)
	}
	scriptInfo, err := os.Stat(filepath.Join(fsDir, "bin/run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if scriptInfo.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable permission on bin/run.sh, got %o", scriptInfo.Mode().Perm())
	}
	gotScript, err := os.ReadFile(filepath.Join(fsDir, "bin/run.sh"))
	if err != nil || !bytes.Equal(gotScript, scriptBytes) {
		t.Fatalf("restored script mismatch: err=%v got=%q", err, gotScript)
	}
	gotLink, err := os.Readlink(filepath.Join(fsDir, "bin/notes-link"))
	if err != nil || gotLink != "../docs/notes.txt" {
		t.Fatalf("restored symlink = %q (err=%v), want ../docs/notes.txt", gotLink, err)
	}
	xattrBuf := make([]byte, 64)
	n, err := unix.Getxattr(filepath.Join(fsDir, "docs/notes.txt"), xattrName, xattrBuf)
	if err != nil {
		if !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EOPNOTSUPP) {
			t.Fatalf("getxattr on restored notes.txt: %v", err)
		}
	} else if !bytes.Equal(xattrBuf[:n], xattrVal) {
		t.Fatalf("restored xattr = %q, want %q", xattrBuf[:n], xattrVal)
	}

	// Verify restored git/repo passes git fsck --full --strict and matches commit & files.
	gitDir := res.GitRepos[gitKey]
	if gitDir == "" {
		t.Fatalf("missing restored git repo path for %s", gitKey)
	}
	fsckCmd := exec.CommandContext(ctx, "git", "-C", gitDir, "fsck", "--full", "--strict")
	if fsckOut, err := fsckCmd.CombinedOutput(); err != nil {
		t.Fatalf("git fsck failed: %v\n%s", err, fsckOut)
	}
	gotZshrc, err := os.ReadFile(filepath.Join(gitDir, "zshrc"))
	if err != nil || string(gotZshrc) != "export EDITOR=nvim\n" {
		t.Fatalf("restored git working tree file mismatch: err=%v got=%q", err, gotZshrc)
	}
	restoredRepo, err := git.PlainOpen(gitDir)
	if err != nil {
		t.Fatal(err)
	}
	headRef, err := restoredRepo.Head()
	if err != nil || headRef.Hash() != commitHash {
		t.Fatalf("restored git HEAD = %v (err=%v), want %s", headRef, err, commitHash)
	}

	// Verify the ssh_private_key Secret decrypted identically and Drive saw zero writes/deletes.
	if !bytes.Equal(decryptedSecret, sshKeyMaterial) {
		t.Fatalf("decrypted ssh_private_key mismatch: got %q", decryptedSecret)
	}
	if n := driveSrv.Count(gdrivetest.KindDelete); n != 0 {
		t.Fatalf("restore deleted %d Drive objects", n)
	}
	if n := driveSrv.Count(gdrivetest.KindCreate, gdrivetest.KindMultipart, gdrivetest.KindResumable, gdrivetest.KindChunk, gdrivetest.KindUpdate); n != 0 {
		t.Fatalf("restore wrote %d Drive objects", n)
	}

	// Step 5: Boot a brand-new blank state root 2 and rehydrate a fresh writable Space.
	stateRoot2 := filepath.Join(t.TempDir(), "state-root-2")
	env2 := startColdStartEnv(ctx, t, stateRoot2)
	t.Cleanup(env2.release)
	rehydrated, err := space_backup_restore.RehydrateSpace(ctx, mounted, space_backup_restore.RehydrateOptions{
		Bus:                  env2.tb.Bus,
		SharedObjectProvider: env2.soProvider,
		SpaceName:            "Mac Backup Rehydrated",
		OwnerType:            sobject.OwnerTypeAccount,
		OwnerID:              env2.accountID,
	})
	if err != nil {
		t.Fatalf("RehydrateSpace: %v", err)
	}
	if rehydrated.SpaceRef == nil || rehydrated.SpaceID == "" || rehydrated.SpaceID == spaceID1 {
		t.Fatalf("expected fresh Space ID distinct from %s, got %+v", spaceID1, rehydrated)
	}
	if !slices.Equal(rehydrated.SecretsRestored, []string{secretKey}) {
		t.Fatalf("expected restored secret %s, got %v", secretKey, rehydrated.SecretsRestored)
	}

	// Mount the rehydrated Space and verify read access, Secret decryption, and new writes.
	mounted2, mountRef2, err := space.ExMountSpaceSoBody(ctx, env2.tb.Bus, rehydrated.SpaceRef, false, nil)
	if err != nil {
		t.Fatalf("mount rehydrated space: %v", err)
	}
	defer mountRef2.Release()
	body2 := mounted2.GetSharedObjectBody()
	engine2 := body2.GetWorldEngine()
	ws2 := world.NewEngineWorldState(engine2, true)

	// Verify rehydrated Secret lives in a fresh nested SharedObject owned by the new Space.
	rtx2, err := engine2.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	rehydratedSecrets, rehydratedSkipped, err := space_backup.CollectSpaceSecrets(ctx, env2.tb.Bus, rtx2)
	rtx2.Discard()
	if err != nil {
		t.Fatalf("CollectSpaceSecrets on rehydrated space: %v", err)
	}
	if len(rehydratedSecrets) != 1 || len(rehydratedSkipped) != 0 {
		t.Fatalf("rehydrated secrets=%d skipped=%d", len(rehydratedSecrets), len(rehydratedSkipped))
	}
	if rehydratedSecrets[0].GetNestedSharedObjectId() == createdSecret.GetNestedSharedObjectId() {
		t.Fatal("rehydrated Secret must use a newly created nested SharedObject ID")
	}
	if !bytes.Equal(rehydratedSecrets[0].GetPayload().GetValue(), sshKeyMaterial) {
		t.Fatal("rehydrated Secret payload mismatch")
	}
	if rehydratedSecrets[0].GetPayload().GetOwnerSpaceId() != rehydrated.SpaceID {
		t.Fatalf("rehydrated Secret owner = %q, want %q", rehydratedSecrets[0].GetPayload().GetOwnerSpaceId(), rehydrated.SpaceID)
	}

	// Write a new file into the rehydrated writable Space and verify it reads back cleanly.
	writer2, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, env2.tb.Logger, ws2, unixfsKey, unixfs_world.FSType_FSType_FS_NODE, "")
	fsHandle2, err := unixfs.NewFSHandle(writer2)
	if err != nil {
		writer2.Release()
		t.Fatal(err)
	}
	err = unixfs_sync.SyncFromFS(ctx, fsHandle2, fstest.MapFS{
		"docs/after-restore.txt": &fstest.MapFile{Data: []byte("written after disaster recovery\n"), Mode: 0o644, ModTime: ts},
	}, unixfs_sync.DeleteMode_DeleteMode_NONE, nil)
	fsHandle2.Release()
	writer2.Release()
	if err != nil {
		t.Fatalf("write into rehydrated space: %v", err)
	}

	// Sync out the rehydrated UnixFS tree to confirm both old and new files exist.
	verifyDir := filepath.Join(t.TempDir(), "verify-rehydrated")
	rtxVerify, err := engine2.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	verifyHandle, err := unixfs_world.BuildFSFromUnixfsRef(ctx, env2.tb.Logger, rtxVerify, "", &unixfs_world.UnixfsRef{ObjectKey: unixfsKey}, false, false, time.Time{})
	if err != nil {
		rtxVerify.Discard()
		t.Fatal(err)
	}
	if err := unixfs_sync.SyncWithOptions(ctx, verifyDir, verifyHandle, unixfs_sync.DeleteMode_DeleteMode_NONE, nil, space_backup_restore.DefaultRestoreOptions().UnixFSOptions); err != nil {
		verifyHandle.Release()
		rtxVerify.Discard()
		t.Fatal(err)
	}
	verifyHandle.Release()
	rtxVerify.Discard()
	if got, err := os.ReadFile(filepath.Join(verifyDir, "docs/after-restore.txt")); err != nil || !strings.Contains(string(got), "disaster recovery") {
		t.Fatalf("new file in rehydrated space missing: err=%v got=%q", err, got)
	}
	if got, err := os.ReadFile(filepath.Join(verifyDir, "docs/notes.txt")); err != nil || !bytes.Equal(got, noteBytes) {
		t.Fatalf("original file in rehydrated space missing: err=%v got=%q", err, got)
	}

	// Verify the re-encrypted git/repo object in the rehydrated Space is readable.
	rtxGit, err := engine2.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	rehydratedGitObj, found, err := rtxGit.GetObject(ctx, gitKey)
	if err != nil || !found {
		rtxGit.Discard()
		t.Fatalf("rehydrated git object missing: found=%v err=%v", found, err)
	}
	rehydratedGitRef, _, err := rehydratedGitObj.GetRootRef(ctx)
	world.ReleaseObjectState(rehydratedGitObj)
	if err != nil {
		rtxGit.Discard()
		t.Fatal(err)
	}
	if err := git_world.ReadRepo(ctx, rtxGit.AccessWorldState, rehydratedGitRef, func(repo *git.Repository) error {
		head, err := repo.Head()
		if err != nil {
			return err
		}
		if head.Hash() != commitHash {
			return errors.New("rehydrated git HEAD hash mismatch")
		}
		return nil
	}); err != nil {
		rtxGit.Discard()
		t.Fatalf("read rehydrated git repo: %v", err)
	}
	rtxGit.Discard()

	// Confirm the rehydrated Space can resume backups cleanly to a new Drive prefix.
	if _, err := engine2.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	seq2, err := engine2.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var head2 *space_world.BackupHead
	if err := world.AccessEngine(ctx, engine2, func(ctx context.Context, eng world.Engine) error {
		be := eng.(space_world.BackupEngine)
		for {
			h, wait := be.GetBackupHead()
			if h != nil && h.Seqno >= seq2 {
				head2 = h
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wait:
			}
		}
	}); err != nil {
		t.Fatalf("wait for rehydrated backup head: %v", err)
	}
	prefix2 := space_backup.SpacePrefix(rehydrated.SpaceID)
	resumeClient := newDriveClient(t, driveSrv, nil)
	resumePass := &space_backup.Pass{
		Log: env2.tb.Logger,
		Snapshot: &space_backup.Snapshot{
			World:          &s4wave_world.WorldRootSnapshot{RootRef: head2.World, Seqno: head2.Seqno},
			RetainedRoots:  head2.Retained,
			Secrets:        rehydratedSecrets,
			SkippedSecrets: rehydratedSkipped,
		},
		Source:            body2.GetSharedObject().GetBlockStore(),
		Local:             kvtx_inmem.NewStore(),
		Destination:       "gdrive/" + driveSrv.RootID() + "/" + rehydrated.SpaceID,
		Prefix:            prefix2,
		RootTypes:         optypes.BlockConstructors(ctx),
		ProviderAccountID: env2.accountID,
		EntityID:          env2.accountID,
		Recipients:        recoveryPubs,
		Open: func(_ context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
			store := block_store_s3.NewPackStore(env2.tb.Logger, resumeClient, "", prefix2, &block_store_s3.PackStoreOptions{
				KeepPacks:  true,
				SoleWriter: true,
				Index:      index,
			})
			return store, resumeClient, store.Close, nil
		},
	}
	resumeOut, err := resumePass.Run(ctx, nil)
	if err != nil || resumeOut.Published == nil || resumeOut.Incomplete != nil {
		t.Fatalf("resumed backup pass on rehydrated space failed: out=%+v err=%v", resumeOut, err)
	}
}
