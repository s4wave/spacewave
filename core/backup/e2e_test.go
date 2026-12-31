//go:build !js && !wasm

package core_backup_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	core_backup "github.com/s4wave/spacewave/core/backup"
	"github.com/s4wave/spacewave/core/session"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/unixfs/folder"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// countingStore wraps an in-memory block store and counts raw stored bytes.
type countingStore struct {
	// StoreOps is the underlying block store.
	block.StoreOps
	// bytes counts newly written block bytes.
	bytes *atomic.Int64
}

// newCountingStore builds a countingStore backed by MockStore.
func newCountingStore() *countingStore {
	return &countingStore{
		StoreOps: block_mock.NewMockStore(0),
		bytes:    &atomic.Int64{},
	}
}

// PutBlock counts newly written block bytes before delegating.
func (s *countingStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	ref, existed, err := s.StoreOps.PutBlock(ctx, data, opts)
	if err == nil && !existed {
		s.bytes.Add(int64(len(data)))
	}
	return ref, existed, err
}

// PutBlockBatch counts newly written batch bytes before delegating.
func (s *countingStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	existed, err := s.StoreOps.PutBlockBatch(ctx, entries)
	if err == nil {
		for i, entry := range entries {
			if !existed[i] {
				s.bytes.Add(int64(len(entry.Data)))
			}
		}
	}
	return existed, err
}

// SetRoots counts blocks written alongside root updates.
func (s *countingStore) SetRoots(ctx context.Context, blocks []*block.PutBatchEntry, roots []block.NamedRoot) error {
	if err := s.StoreOps.SetRoots(ctx, blocks, roots); err != nil {
		return err
	}
	for _, entry := range blocks {
		s.bytes.Add(int64(len(entry.Data)))
	}
	return nil
}

// BeginReadOperation preserves counting across read scopes.
func (s *countingStore) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	inner, release, err := s.StoreOps.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &countingStore{StoreOps: inner, bytes: s.bytes}, release, nil
}

// OpenStage preserves counting across staged block writes.
func (s *countingStore) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	staged, release, err := block.OpenStage(ctx, s.StoreOps)
	if err != nil {
		return nil, nil, err
	}
	return &countingStore{StoreOps: staged, bytes: s.bytes}, release, nil
}

// newTestWorldEngine creates an encrypted in-memory world_block.Engine with a
// FileSegmentStore layered behind a countingStore.
func newTestWorldEngine(t *testing.T) (*world_block.Engine, *block_store_filesegment.Index, *store_kvtx_inmem.Store, *countingStore, *logrus.Entry) {
	t.Helper()

	// Configure a Space encryption transform and FileSegmentStore overlay.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	encConf := &transform_blockenc.Config{
		BlockEnc: blockenc.DefaultBlockEnc,
		Key:      bytes.Repeat([]byte{7}, 32),
	}
	enc, err := transform_blockenc.NewBlockEnc(encConf)
	if err != nil {
		t.Fatal(err)
	}
	tconf, err := block_transform.NewConfig([]config.Config{encConf})
	if err != nil {
		t.Fatal(err)
	}
	xfrm := block_transform.NewTransformerWithSteps([]block_transform.Step{enc})
	idxStore := store_kvtx_inmem.NewStore()
	idx := block_store_filesegment.NewIndex(idxStore, nil)
	fss := block_store_filesegment.NewStore(idx)
	fss.SetTransformer(xfrm)
	vol := newCountingStore()
	combined := fss.Behind(vol)

	// Start the World engine.
	rootCursor := bucket_lookup.NewCursor(ctx, nil, le, transform_all.BuildFactorySet(), combined, xfrm, nil, nil, tconf)
	eng, err := world_block.NewEngine(ctx, le, rootCursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, idx, idxStore, vol, le
}

// runGit executes a host git command with fixed author identity and timestamp.
func runGit(t *testing.T, dir string, commitUnix int64, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	env := make([]string, 0, len(os.Environ())+6)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=") || strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	if commitUnix > 0 {
		ts := strconv.FormatInt(commitUnix, 10) + " +0000"
		env = append(env, "GIT_AUTHOR_DATE="+ts, "GIT_COMMITTER_DATE="+ts)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
}

// publishSealedIndex writes a sealed SpaceBackup index for spaceID at seqno to Drive.
func publishSealedIndex(t *testing.T, client *block_store_gdrive.Client, spaceID string, seqno uint64, pub crypto.PubKey) string {
	t.Helper()
	snap := &space_backup.Snapshot{
		World: &s4wave_world.WorldRootSnapshot{
			Seqno: seqno,
		},
	}
	sealed, err := space_backup.Seal(snap, "local-account", "entity-1", []crypto.PubKey{pub})
	if err != nil {
		t.Fatal(err)
	}
	key := space_backup.IndexKey(space_backup.SpacePrefix(spaceID), seqno)
	if err := client.PutObject(t.Context(), "", key, sealed, "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	return key
}

// readSnapshotFile opens a historical snapshot UnixFS tree and reads parts.
func readSnapshotFile(t *testing.T, eng *world_block.Engine, le *logrus.Entry, filesObjKey string, parts []string) ([]byte, error) {
	t.Helper()
	ctx := t.Context()
	rtx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer rtx.Discard()
	cur, err := unixfs_world.BuildFSFromUnixfsRef(ctx, le, rtx, "", &unixfs_world.UnixfsRef{ObjectKey: filesObjKey}, false, false, time.Time{})
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		next, err := cur.Lookup(ctx, part)
		cur.Release()
		if err != nil {
			return nil, err
		}
		cur = next
	}
	defer cur.Release()
	return unixfs.ReadFile(ctx, cur)
}

// readSnapshotEntry reads the contents of a file or the target of a link at the
// top of a UnixFS object.
func readSnapshotEntry(t *testing.T, eng *world_block.Engine, le *logrus.Entry, filesObjKey, name string) (string, error) {
	// Open the entry in the current World.
	t.Helper()
	ctx := t.Context()
	rtx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		return "", err
	}
	defer rtx.Discard()
	root, err := unixfs_world.BuildFSFromUnixfsRef(ctx, le, rtx, "", &unixfs_world.UnixfsRef{ObjectKey: filesObjKey}, false, false, time.Time{})
	if err != nil {
		return "", err
	}
	defer root.Release()
	entry, err := root.Lookup(ctx, name)
	if err != nil {
		return "", err
	}
	defer entry.Release()

	// Read it as what it is.
	nodeType, err := entry.GetNodeType(ctx)
	if err != nil {
		return "", err
	}
	if nodeType.GetIsSymlink() {
		target, isAbs, err := entry.Readlink(ctx, "")
		return unixfs.JoinLinkTarget(target, isAbs), err
	}
	data, err := unixfs.ReadFile(ctx, entry)
	return string(data), err
}

// TestMacBackupPhase4EndToEnd exercises the complete Phase 4 contract over a
// test home directory with personal files, a Space-delegated repo with a
// path-mismatched submodule, dirty/unpushed Git worktrees, a mock ~/.spacewave/
// (plus a symlink pointing into it), >20 browsable snapshots, and Google Drive
// DurabilityReceipt transitions.
func TestMacBackupPhase4EndToEnd(t *testing.T) {
	// Set up a test home directory containing every required folder class.
	ctx := t.Context()
	home := t.TempDir()

	// 1. Personal files, dotfile, and symlink.
	docsDir := filepath.Join(home, "Documents")
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, "journal.txt"), []byte("entry-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	largePersonal := bytes.Repeat([]byte("PERSONAL_INPLACE_PAYLOAD_"), 1500)
	if err := os.WriteFile(filepath.Join(docsDir, "large.bin"), largePersonal, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("export EDITOR=nvim\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Ambiguous folder kept out until the user decides.
	if err := os.MkdirAll(filepath.Join(home, "legal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "legal", "contract.txt"), []byte("confidential-legal"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Mock ~/.spacewave/ state directory and a sneaky symlink pointing into it.
	swDir := filepath.Join(home, ".spacewave")
	if err := os.MkdirAll(swDir, 0o755); err != nil {
		t.Fatal(err)
	}
	swPayload := bytes.Repeat([]byte("SPACEWAVE_STATE_SECRET_DB_"), 4096)
	if err := os.WriteFile(filepath.Join(swDir, "p_local_state.s4wave"), swPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(swDir, filepath.Join(home, "sneaky-state-link")); err != nil {
		t.Fatal(err)
	}

	// 4. Space-delegated repository (orgrepo) with 512 KiB of foreign bytes
	//    and a .gitmodules submodule whose path differs from its section name.
	companyDir := filepath.Join(home, "company")
	if err := os.MkdirAll(companyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, companyDir, 1700000100, "init", "-b", "main")
	runGit(t, companyDir, 0, "remote", "add", "space", "spacewave://logbook/logbook/git")
	foreignBlob := bytes.Repeat([]byte("FOREIGN_COMPANY_IP_BYTES_DO_NOT_COPY_"), 16384)
	if err := os.WriteFile(filepath.Join(companyDir, "secret-company-code.bin"), foreignBlob, 0o644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(companyDir, "repos", "client_golang")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, subDir, 1700000150, "init", "-b", "main")
	runGit(t, subDir, 0, "remote", "add", "origin", "spacewave://aperture/repo/go-prometheus-client-lite")
	if err := os.WriteFile(filepath.Join(subDir, "sub.go"), []byte("package client\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, subDir, 1700000150, "add", "sub.go")
	runGit(t, subDir, 1700000150, "commit", "-m", "initial submodule commit")
	gitmodules := "[submodule \"repos/go-prometheus-client-lite\"]\n\tpath = repos/client_golang\n\turl = spacewave://aperture/repo/go-prometheus-client-lite\n"
	if err := os.WriteFile(filepath.Join(companyDir, ".gitmodules"), []byte(gitmodules), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, companyDir, 1700000100, "add", "secret-company-code.bin", ".gitmodules")
	runGit(t, companyDir, 1700000100, "commit", "-m", "initial company commit")
	// Add a fake remote tracking ref on companyDir so its own commits look pushed
	// while its submodule remains unpushed (older timestamp 1700000150).
	runGit(t, companyDir, 0, "update-ref", "refs/remotes/space/main", "HEAD")

	// 5. Real bare remote + primary checkout + linked Git worktree under ~/wt/
	//    with older unpushed commits, modified tracked file, and untracked file.
	remoteBare := filepath.Join(t.TempDir(), "remote.git")
	if err := os.MkdirAll(remoteBare, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, remoteBare, 0, "init", "--bare")

	wtRoot := filepath.Join(home, "wt")
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	mainRepo := filepath.Join(wtRoot, "app-main")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, mainRepo, 1700000010, "init", "-b", "main")
	runGit(t, mainRepo, 0, "remote", "add", "origin", remoteBare)
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, mainRepo, 1700000010, "add", "README.md")
	runGit(t, mainRepo, 1700000010, "commit", "-m", "base commit")
	runGit(t, mainRepo, 0, "push", "-u", "origin", "main")

	// Create a linked Git worktree with 2 unpushed commits (oldest at 1700000050),
	// 1 modified tracked file, and 1 untracked file.
	linkedWT := filepath.Join(wtRoot, "app-feature")
	runGit(t, mainRepo, 0, "worktree", "add", "-b", "feat/wip", linkedWT, "main")
	if err := os.WriteFile(filepath.Join(linkedWT, "feature.go"), []byte("package feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, linkedWT, 1700000050, "add", "feature.go")
	runGit(t, linkedWT, 1700000050, "commit", "-m", "unpushed commit 1")
	if err := os.WriteFile(filepath.Join(linkedWT, "feature.go"), []byte("package feat\n// v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, linkedWT, 1700000090, "add", "feature.go")
	runGit(t, linkedWT, 1700000090, "commit", "-m", "unpushed commit 2")
	// Modify tracked README.md and add an untracked file.
	if err := os.WriteFile(filepath.Join(linkedWT, "README.md"), []byte("hello edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linkedWT, "scratch.tmp"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Build the Personal Backup Space World engine and runner.
	eng, idx, idxStore, vol, le := newTestWorldEngine(t)
	runner := core_backup.NewBackupRunner(eng, idx, nil, nil)
	baseTime := time.Unix(1700001000, 0).UTC()
	var tick atomic.Int64

	// Run 22 backup passes mutating Documents/journal.txt on every pass to prove
	// >20 immutable browsable snapshots are retained under the current World root.
	const totalSnapshots = 22
	results := make([]*core_backup.RunResult, 0, totalSnapshots)
	for i := range totalSnapshots {
		ver := strconv.Itoa(i + 1)
		if err := os.WriteFile(filepath.Join(docsDir, "journal.txt"), []byte("entry-v"+ver), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := runner.Run(ctx, core_backup.RunOptions{
			HomeDir:         home,
			MachineID:       "mac-test-1",
			MachineName:     "test-mac",
			PersonalSpaceID: "personal-backup",
			WorldSeqno:      uint64(i + 1),
			FolderLinkOptions: &folder.FolderLinkOptions{
				IncludeSymlinks:    true,
				IncludeXattrs:      false,
				HonorBackupExclude: false,
				Background:         true,
			},
			Now: func() time.Time {
				step := tick.Add(1)
				return baseTime.Add(time.Duration(step) * time.Second)
			},
		})
		if err != nil {
			t.Fatalf("backup run %d: %v", i+1, err)
		}
		results = append(results, res)
	}

	// Verify zero foreign bytes from orgrepo or ~/.spacewave/ entered the
	// Personal Backup Space Volume or UnixFS tree.
	if gotBytes := vol.bytes.Load(); gotBytes >= int64(len(foreignBlob)) {
		t.Fatalf("personal backup volume grew by %d bytes (>= foreign blob %d bytes)", gotBytes, len(foreignBlob))
	}
	idxTx, err := idxStore.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	var segCount int
	if err := idxTx.ScanPrefix(ctx, nil, func(key, value []byte) error {
		segCount++
		k := string(key)
		v := string(value)
		if strings.Contains(k, "company") || strings.Contains(v, "company") || strings.Contains(k, ".spacewave") || strings.Contains(v, ".spacewave") || strings.Contains(k, "sneaky-state-link") || strings.Contains(v, "sneaky-state-link") {
			t.Fatalf("segment index leaked forbidden or delegated path: key=%q", k)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if segCount == 0 {
		t.Fatal("expected large.bin to be indexed in FileSegmentStore")
	}
	idxTx.Discard()
	gotLarge, err := readSnapshotFile(t, eng, le, results[0].SnapshotFilesObjectKey, []string{"Documents", "large.bin"})
	if err != nil || !bytes.Equal(gotLarge, largePersonal) {
		t.Fatalf("snapshot 1 large.bin mismatch: len=%d err=%v", len(gotLarge), err)
	}
	latest := results[len(results)-1]
	for _, forbiddenPath := range [][]string{
		{"company", "secret-company-code.bin"},
		{".spacewave", "p_local_state.s4wave"},
		{"sneaky-state-link", "p_local_state.s4wave"},
		{"legal", "contract.txt"},
	} {
		if _, err := readSnapshotFile(t, eng, le, latest.SnapshotFilesObjectKey, forbiddenPath); err == nil {
			t.Fatalf("forbidden or non-personal path %v unexpectedly present in backup UnixFS", forbiddenPath)
		}
	}

	// Verify ~/.spacewave/ and sneaky-state-link are locked EXCLUDE and skipped.
	var foundSpacewaveSkipped, foundLegalNeedsChoice bool
	for _, sk := range latest.Snapshot.GetSkipped() {
		if sk.GetPath() == ".spacewave" && sk.GetDisposition() == s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE {
			foundSpacewaveSkipped = true
		}
		if sk.GetPath() == "legal" && sk.GetDisposition() == s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_NEEDS_CHOICE {
			foundLegalNeedsChoice = true
		}
	}
	if !foundSpacewaveSkipped {
		t.Fatalf("expected .spacewave in Skipped, got %+v", latest.Snapshot.GetSkipped())
	}
	if !foundLegalNeedsChoice {
		t.Fatalf("expected legal as NEEDS_CHOICE in Skipped, got %+v", latest.Snapshot.GetSkipped())
	}

	// Verify DelegatedFolders recorded both orgrepo (logbook) and its
	// path-keyed submodule repos/client_golang (aperture).
	delegatedByPath := make(map[string]*s4wave_backup.DelegatedFolder, len(latest.Snapshot.GetDelegatedFolders()))
	for _, df := range latest.Snapshot.GetDelegatedFolders() {
		delegatedByPath[df.GetPath()] = df
	}
	if df := delegatedByPath["company"]; df == nil || df.GetRef().GetSpaceId() != "logbook" || df.GetRef().GetObjectKey() != "logbook/git" {
		t.Fatalf("missing or wrong company CrossSpaceRef: %+v", df)
	}
	if df := delegatedByPath["company/repos/client_golang"]; df == nil || df.GetRef().GetSpaceId() != "aperture" || df.GetRef().GetObjectKey() != "repo/go-prometheus-client-lite" {
		t.Fatalf("missing or wrong path-keyed submodule CrossSpaceRef: %+v", df)
	}

	// Verify Git warnings report accurate dirty/unpushed counts sorted oldest first:
	// wt/app-feature (oldest commit 1700000050, 2 unpushed, 1 uncommitted, 1 untracked)
	// precedes company/repos/client_golang (oldest commit 1700000150, 1 unpushed).
	warnings := latest.Snapshot.GetGitWarnings()
	if len(warnings) < 2 {
		t.Fatalf("expected at least 2 Git warnings, got %+v", warnings)
	}
	firstWarn := warnings[0]
	if firstWarn.GetPath() != "wt/app-feature" || firstWarn.GetUnpushedCommits() != 2 || firstWarn.GetUncommittedFiles() != 1 || firstWarn.GetUntrackedFiles() != 1 {
		t.Fatalf("first warning mismatch: %+v", firstWarn)
	}
	secondWarn := warnings[1]
	if secondWarn.GetPath() != "company/repos/client_golang" || secondWarn.GetUnpushedCommits() != 1 {
		t.Fatalf("second warning mismatch: %+v", secondWarn)
	}
	if firstWarn.GetOldestDirtyUnixMs() >= secondWarn.GetOldestDirtyUnixMs() {
		t.Fatalf("warnings not sorted oldest first: first=%d second=%d", firstWarn.GetOldestDirtyUnixMs(), secondWarn.GetOldestDirtyUnixMs())
	}

	// Verify all 22 snapshots exist, are immutable, and every historical snapshot
	// reads its exact version of Documents/journal.txt plus .zshrc.
	ws := world.NewEngineWorldState(eng, true)
	listedKeys, err := s4wave_backup.ListBackupSnapshotKeys(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(listedKeys) != totalSnapshots {
		t.Fatalf("listed %d snapshots, want %d", len(listedKeys), totalSnapshots)
	}
	if err := s4wave_backup.CreateBackupSnapshot(ctx, ws, results[0].SnapshotObjectKey, results[0].Snapshot); !errors.Is(err, s4wave_backup.ErrSnapshotImmutable) {
		t.Fatalf("expected ErrSnapshotImmutable on snapshot overwrite, got %v", err)
	}
	for i, res := range results {
		want := "entry-v" + strconv.Itoa(i+1)
		got, err := readSnapshotFile(t, eng, le, res.SnapshotFilesObjectKey, []string{"Documents", "journal.txt"})
		if err != nil || string(got) != want {
			t.Fatalf("snapshot %d journal.txt = %q, err=%v; want %q", i+1, string(got), err, want)
		}
	}
	gotZsh, err := readSnapshotFile(t, eng, le, latest.SnapshotFilesObjectKey, []string{".zshrc"})
	if err != nil || string(gotZsh) != "export EDITOR=nvim\n" {
		t.Fatalf(".zshrc = %q, err=%v", string(gotZsh), err)
	}

	// Verify exact DurabilityReceipt transitions against a real fake Google Drive
	// server using core/space/backup Seal + ProbeDriveReceipt.
	srv := gdrivetest.New(t)
	driveClient, err := block_store_gdrive.NewClient(block_store_gdrive.Config{
		RootFolderID: srv.RootID(),
		Endpoint:     srv.URL(),
		HTTPClient:   srv.HTTPClient(),
		MinBackoff:   time.Millisecond,
		MaxBackoff:   4 * time.Millisecond,
		MaxAttempts:  3,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubPeerID, err := peer.IDFromPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	settingsNoKey := &account_settings.AccountSettings{}
	settingsWithKey := &account_settings.AccountSettings{
		EntityKeypairs: []*session.EntityKeypair{{PeerId: pubPeerID.String()}},
	}
	if core_backup.HasRegisteredRecoveryKey(settingsNoKey) || !core_backup.HasRegisteredRecoveryKey(settingsWithKey) {
		t.Fatal("HasRegisteredRecoveryKey returned wrong value")
	}

	// Transition 1: No index on Drive -> Only on this Mac.
	eval1, err := core_backup.EvaluateDriveDurability(ctx, driveClient, "", "personal-backup", "gdrive-1", latest.Snapshot.GetWorldSeqno(), latest.Snapshot, true, nil)
	if err != nil || eval1.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC {
		t.Fatalf("state 1 = %v, err=%v; want ONLY_ON_THIS_MAC", eval1, err)
	}

	// Transition 2: Backup Space published on Drive at seqno 22, no recovery key -> Copied, no recovery kit yet.
	publishSealedIndex(t, driveClient, "personal-backup", latest.Snapshot.GetWorldSeqno(), pub)
	eval2, err := core_backup.EvaluateDriveDurability(ctx, driveClient, "", "personal-backup", "gdrive-1", latest.Snapshot.GetWorldSeqno(), latest.Snapshot, core_backup.HasRegisteredRecoveryKey(settingsNoKey), nil)
	if err != nil || eval2.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_COPIED_NO_RECOVERY_KIT {
		t.Fatalf("state 2 = %v, err=%v; want COPIED_NO_RECOVERY_KIT", eval2, err)
	}

	// Transition 3: Recovery key registered, backup Space published, referenced Spaces missing -> Protected, except 2 folders.
	eval3, err := core_backup.EvaluateDriveDurability(ctx, driveClient, "", "personal-backup", "gdrive-1", latest.Snapshot.GetWorldSeqno(), latest.Snapshot, core_backup.HasRegisteredRecoveryKey(settingsWithKey), nil)
	if err != nil || eval3.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED_EXCEPT_FOLDERS || eval3.GetSummary() != "Protected, except 2 folders" {
		t.Fatalf("state 3 = %v, err=%v; want Protected, except 2 folders", eval3, err)
	}

	// Transition 4: Only one of the two referenced Spaces published -> Protected, except 1 folder.
	publishSealedIndex(t, driveClient, "logbook", 4, pub)
	eval4, err := core_backup.EvaluateDriveDurability(ctx, driveClient, "", "personal-backup", "gdrive-1", latest.Snapshot.GetWorldSeqno(), latest.Snapshot, true, nil)
	if err != nil || eval4.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED_EXCEPT_FOLDERS || eval4.GetSummary() != "Protected, except 1 folder" {
		t.Fatalf("state 4 = %v, err=%v; want Protected, except 1 folder", eval4, err)
	}

	// Transition 5: Both referenced Spaces (logbook + aperture) AND backup Space
	// published on Drive + recovery key registered -> Protected.
	publishSealedIndex(t, driveClient, "aperture", 9, pub)
	eval5, err := core_backup.EvaluateDriveDurability(ctx, driveClient, "", "personal-backup", "gdrive-1", latest.Snapshot.GetWorldSeqno(), latest.Snapshot, true, nil)
	if err != nil || eval5.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED || eval5.GetSummary() != "Protected" {
		t.Fatalf("state 5 = %v, err=%v; want PROTECTED", eval5, err)
	}

	// Verify ReceiptFromPublished and ReceiptFromSpaceBackupState extract accurate Drive receipts.
	pubKey := space_backup.IndexKey(space_backup.SpacePrefix("personal-backup"), 22)
	pubReceipt := core_backup.ReceiptFromPublished("personal-backup", "gdrive-1", &space_backup.Published{
		Key:                  pubKey,
		PublishedUnixSeconds: 1700002000,
		Snapshot: &space_backup.Snapshot{
			World: &s4wave_world.WorldRootSnapshot{Seqno: 22},
		},
	})
	if pubReceipt == nil || !pubReceipt.GetComplete() || pubReceipt.GetSeqno() != 22 || pubReceipt.GetIndexKey() != pubKey {
		t.Fatalf("ReceiptFromPublished mismatch: %+v", pubReceipt)
	}
	stateReceipt := core_backup.ReceiptFromSpaceBackupState(&account_settings.SpaceBackupState{
		Backup: &account_settings.SpaceBackup{SpaceId: "aperture", StorageBackendId: "gdrive-1"},
		NewestIndex: &account_settings.SpaceBackupIndexInfo{
			Key:                  space_backup.IndexKey(space_backup.SpacePrefix("aperture"), 9),
			Seqno:                9,
			PublishedUnixSeconds: 1700002001,
		},
	})
	if stateReceipt == nil || !stateReceipt.GetComplete() || stateReceipt.GetSeqno() != 9 || stateReceipt.GetSpaceId() != "aperture" {
		t.Fatalf("ReceiptFromSpaceBackupState mismatch: %+v", stateReceipt)
	}
}

// errRoundTripper fails every HTTP request with a deterministic error or status.
type errRoundTripper struct {
	// err is returned directly when non-nil.
	err error
	// statusCode is returned as an HTTP error response when err is nil.
	statusCode int
}

// RoundTrip implements http.RoundTripper for Drive error propagation tests.
func (e errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	if e.err != nil {
		return nil, e.err
	}
	return &http.Response{
		StatusCode: e.statusCode,
		Body:       http.NoBody,
		Header:     make(http.Header),
	}, nil
}

// TestNestedSpaceFolderAndCustomHomeForbiddenInFolderLink verifies defense in
// depth for Items 3 and 8: a nested KnownSpaceFolder under Documents/ and a
// symlink inside Documents/ pointing to non-default HomeDir/.spacewave copy
// zero forbidden or foreign bytes into Volume, FileSegmentStore, or UnixFS.
func TestNestedSpaceFolderAndCustomHomeForbiddenInFolderLink(t *testing.T) {
	// Build a custom home directory distinct from os.UserHomeDir().
	ctx := t.Context()
	home := t.TempDir()
	swDir := filepath.Join(home, ".spacewave")
	nestedSpace := filepath.Join(home, "Documents", "work", "secret-space")
	if err := os.MkdirAll(swDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nestedSpace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swDir, "state.s4wave"), bytes.Repeat([]byte("SW_STATE_"), 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	foreignPayload := bytes.Repeat([]byte("NESTED_FOREIGN_SPACE_BYTES_"), 12000)
	if err := os.WriteFile(filepath.Join(nestedSpace, "secret.bin"), foreignPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Documents", "safe.txt"), []byte("personal-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Documents", "work", "personal.txt"), []byte("work-personal-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(swDir, filepath.Join(home, "Documents", "link-to-sw")); err != nil {
		t.Fatal(err)
	}

	// Run a backup pass with the nested KnownSpaceFolder.
	eng, idx, idxStore, vol, le := newTestWorldEngine(t)
	runner := core_backup.NewBackupRunner(eng, idx, nil, nil)
	res, err := runner.Run(ctx, core_backup.RunOptions{
		HomeDir:         home,
		MachineID:       "mac-nested-1",
		PersonalSpaceID: "personal-backup",
		Classify: core_backup.ClassifyOptions{
			SpaceFolders: []core_backup.KnownSpaceFolder{
				{
					Path: "Documents/work/secret-space",
					Ref:  &s4wave_space.CrossSpaceRef{SpaceId: "aperture", ObjectKey: "nested/secret"},
				},
			},
		},
		FolderLinkOptions: &folder.FolderLinkOptions{
			IncludeSymlinks:    true,
			IncludeXattrs:      false,
			HonorBackupExclude: false,
			Background:         true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify personal files were captured while zero foreign or .spacewave bytes leaked.
	if got, err := readSnapshotFile(t, eng, le, res.SnapshotFilesObjectKey, []string{"Documents", "safe.txt"}); err != nil || string(got) != "personal-ok" {
		t.Fatalf("Documents/safe.txt = %q, err=%v", string(got), err)
	}
	if got, err := readSnapshotFile(t, eng, le, res.SnapshotFilesObjectKey, []string{"Documents", "work", "personal.txt"}); err != nil || string(got) != "work-personal-ok" {
		t.Fatalf("Documents/work/personal.txt = %q, err=%v", string(got), err)
	}
	for _, blocked := range [][]string{
		{"Documents", "work", "secret-space", "secret.bin"},
		{"Documents", "link-to-sw", "state.s4wave"},
	} {
		if _, err := readSnapshotFile(t, eng, le, res.SnapshotFilesObjectKey, blocked); err == nil {
			t.Fatalf("blocked nested path %v unexpectedly present in backup UnixFS", blocked)
		}
	}
	if vol.bytes.Load() >= int64(len(foreignPayload)) {
		t.Fatalf("volume bytes %d >= foreign payload %d", vol.bytes.Load(), len(foreignPayload))
	}
	idxTx, err := idxStore.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer idxTx.Discard()
	if err := idxTx.ScanPrefix(ctx, nil, func(key, value []byte) error {
		k, v := string(key), string(value)
		if strings.Contains(k, "secret-space") || strings.Contains(v, "secret-space") || strings.Contains(k, ".spacewave") || strings.Contains(v, ".spacewave") {
			t.Fatalf("segment index leaked nested forbidden/delegated path: %q", k)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestProbeDriveReceiptPropagatesErrorsAndRejectsDegradedBackupState verifies
// Item 6 (ListObjects transport/auth errors propagate instead of returning
// nil, nil) and Item 9 (ReceiptFromSpaceBackupState rejects degraded states).
func TestProbeDriveReceiptPropagatesErrorsAndRejectsDegradedBackupState(t *testing.T) {
	// Verify ProbeDriveReceipt and EvaluateDriveDurability propagate HTTP 403 and transport errors.
	ctx := t.Context()
	srv := gdrivetest.New(t)
	snap := &s4wave_backup.BackupSnapshot{SnapshotId: "snap-1", WorldSeqno: 1}
	for _, tc := range []struct {
		name string
		rt   http.RoundTripper
	}{
		{name: "http-403", rt: errRoundTripper{statusCode: http.StatusForbidden}},
		{name: "http-500", rt: errRoundTripper{statusCode: http.StatusInternalServerError}},
		{name: "transport", rt: errRoundTripper{err: errors.New("connection reset by peer")}},
	} {
		client, err := block_store_gdrive.NewClient(block_store_gdrive.Config{
			RootFolderID: srv.RootID(),
			Endpoint:     srv.URL(),
			HTTPClient:   &http.Client{Transport: tc.rt},
			MinBackoff:   time.Millisecond,
			MaxBackoff:   2 * time.Millisecond,
			MaxAttempts:  1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if receipt, err := core_backup.ProbeDriveReceipt(ctx, client, "", "personal-backup", "gdrive-1"); err == nil || receipt != nil {
			t.Fatalf("%s: expected error from ProbeDriveReceipt, got receipt=%+v err=%v", tc.name, receipt, err)
		}
		if eval, err := core_backup.EvaluateDriveDurability(ctx, client, "", "personal-backup", "gdrive-1", 1, snap, true, nil); err == nil || eval != nil {
			t.Fatalf("%s: expected error from EvaluateDriveDurability, got eval=%+v err=%v", tc.name, eval, err)
		}
	}

	// Verify ReceiptFromSpaceBackupState returns nil for all failed, incomplete, and waiting states.
	newest := &account_settings.SpaceBackupIndexInfo{
		Key:                  space_backup.IndexKey(space_backup.SpacePrefix("personal-backup"), 10),
		Seqno:                10,
		PublishedUnixSeconds: 1700002000,
	}
	conf := &account_settings.SpaceBackup{SpaceId: "personal-backup", StorageBackendId: "gdrive-1"}
	degraded := []*account_settings.SpaceBackupState{
		{Backup: conf, NewestIndex: newest, State: &account_settings.SpaceBackupState_Failed{Failed: &account_settings.SpaceBackupFailure{Message: "boom"}}},
		{Backup: conf, NewestIndex: newest, State: &account_settings.SpaceBackupState_Incomplete{Incomplete: &account_settings.SpaceBackupIncomplete{HoleCount: 2}}},
		{Backup: conf, NewestIndex: newest, State: &account_settings.SpaceBackupState_WaitingSignIn{WaitingSignIn: &account_settings.SpaceBackupWaiting{}}},
		{Backup: conf, NewestIndex: newest, State: &account_settings.SpaceBackupState_WaitingQuota{WaitingQuota: &account_settings.SpaceBackupWaiting{}}},
		{Backup: conf, NewestIndex: newest, State: &account_settings.SpaceBackupState_WaitingUploadLimit{WaitingUploadLimit: &account_settings.SpaceBackupWaiting{}}},
	}
	for i, st := range degraded {
		if r := core_backup.ReceiptFromSpaceBackupState(st); r != nil {
			t.Fatalf("degraded state %d unexpectedly emitted receipt %+v", i, r)
		}
	}

	// Verify UpToDate and Idle with a valid NewestIndex still emit Complete: true.
	for _, healthy := range []*account_settings.SpaceBackupState{
		{Backup: conf, NewestIndex: newest, State: &account_settings.SpaceBackupState_UpToDate{UpToDate: newest}},
		{Backup: conf, NewestIndex: newest, State: &account_settings.SpaceBackupState_Idle{Idle: &account_settings.SpaceBackupIdle{}}},
	} {
		if r := core_backup.ReceiptFromSpaceBackupState(healthy); r == nil || !r.GetComplete() || r.GetSeqno() != 10 {
			t.Fatalf("healthy state returned %+v, want Complete seqno=10", r)
		}
	}
}
