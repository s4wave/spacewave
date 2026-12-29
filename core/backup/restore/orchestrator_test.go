//go:build !js && !wasm

package backup_restore_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	core_backup "github.com/s4wave/spacewave/core/backup"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_macos_launchagent "github.com/s4wave/spacewave/core/backup/macos/launchagent"
	backup_macos_mock "github.com/s4wave/spacewave/core/backup/macos/mock"
	backup_macos_preferences "github.com/s4wave/spacewave/core/backup/macos/preferences"
	backup_macos_toolchain "github.com/s4wave/spacewave/core/backup/macos/toolchain"
	backup_restore "github.com/s4wave/spacewave/core/backup/restore"
	core_git "github.com/s4wave/spacewave/core/git"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	git_block "github.com/s4wave/spacewave/db/git/block"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// TestRestoreInterruptedResumeIdempotentAndNoSecretLeak proves that:
//  1. Preflight summarizes all 6 stages and writes zero bytes before approval.
//  2. Interrupting mid-restore after Stage 3 leaves a 0600 checkpoint with
//     zero secret plaintext leaked into it.
//  3. Resuming skips completed Stages 1-3 idempotently, completes Stages 4-6,
//     restores secrets with 0600 perms, preserves symlinks/perms on personal
//     files, imports only picked macOS preference domains with zero symlinks,
//     and restores both open cross-Space Git repos and standalone Git clones.
func TestRestoreInterruptedResumeIdempotentAndNoSecretLeak(t *testing.T) {
	// Build a real backup Space with personal files, dotfiles, sealed secret,
	// open cross-Space git/repo, and standalone Git remote.
	ctx := t.Context()
	fx := buildRestoreFixture(t, false)
	targetHome := filepath.Join(t.TempDir(), "restored-home")

	// Set up a mock macOS CommandRunner handling brew, go, defaults, launchctl, and real git.
	runner := newMacOSAndGitRunner(t)
	pickedKey := backup_macos_preferences.DomainKey{
		Scope:  backup_macos_preferences.ScopePortable,
		Domain: "com.example.picked",
	}
	fixedNow := func() time.Time { return time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC) }

	// Step 1: Preflight must be strictly read-only (WritesNeedApproval).
	orch1, err := backup_restore.NewOrchestrator(fx.source, backup_restore.Options{
		HomeDir:                  targetHome,
		HostOS:                   "darwin",
		CommandRunner:            runner,
		CrossSpace:               fx.crossSpace,
		PickedPreferenceDomains:  map[backup_macos_preferences.DomainKey]bool{pickedKey: true},
		SkipRunningCheck:         true,
		SkipLaunchAgentBootstrap: true,
		LostDeviceKey:            "device/lost-mac",
		Now:                      fixedNow,
		AfterStage: func(stage backup_restore.StageID) error {
			if stage == backup_restore.StageDotfiles {
				return errors.New("simulated power loss after stage 3")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := orch1.Preflight(ctx)
	if err != nil {
		t.Fatalf("Preflight failed: %v", err)
	}
	if _, statErr := os.Lstat(targetHome); !os.IsNotExist(statErr) {
		t.Fatalf("Preflight must not create target home before approval; statErr=%v", statErr)
	}
	checklist := backup_restore.FormatPreflight(report)
	if !strings.Contains(checklist, "1. Apps & toolchains") || !strings.Contains(checklist, "device/lost-mac") {
		t.Fatalf("preflight checklist missing expected sections:\n%s", checklist)
	}

	// Step 2: Execute and interrupt cleanly after Stage 3.
	if _, err := orch1.Execute(ctx); err == nil || !strings.Contains(err.Error(), "simulated power loss") {
		t.Fatalf("expected simulated interruption error after Stage 3, got %v", err)
	}
	cpPath := filepath.Join(targetHome, backup_restore.DefaultCheckpointFilename)
	cpInfo, err := os.Lstat(cpPath)
	if err != nil {
		t.Fatalf("expected checkpoint at %s: %v", cpPath, err)
	}
	if cpInfo.Mode().Perm() != 0o600 {
		t.Fatalf("checkpoint perms = %o, want 0600", cpInfo.Mode().Perm())
	}
	cpBytes, err := os.ReadFile(cpPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(cpBytes, []byte(fx.secretPlaintext)) {
		t.Fatal("checkpoint leaked secret plaintext!")
	}

	// Verify SSH key restored in Stage 2 has strict 0600 perms and Stage 5 has not run yet.
	sshKeyPath := filepath.Join(targetHome, ".ssh", "id_ed25519")
	sshInfo, err := os.Lstat(sshKeyPath)
	if err != nil {
		t.Fatalf("expected restored SSH key at %s: %v", sshKeyPath, err)
	}
	if sshInfo.Mode().Perm() != 0o600 {
		t.Fatalf("restored SSH key perms = %o, want 0600", sshInfo.Mode().Perm())
	}
	if _, err := os.Lstat(filepath.Join(targetHome, "Documents", "journal.md")); !os.IsNotExist(err) {
		t.Fatalf("Stage 5 personal files should not exist before resume; err=%v", err)
	}

	// Step 3: Resume restore without interruption; Stages 1-3 must be skipped idempotently.
	brewCallsBeforeResume := runner.CountByName("brew")
	orch2, err := backup_restore.NewOrchestrator(fx.source, backup_restore.Options{
		HomeDir:                  targetHome,
		HostOS:                   "darwin",
		CommandRunner:            runner,
		CrossSpace:               fx.crossSpace,
		PickedPreferenceDomains:  map[backup_macos_preferences.DomainKey]bool{pickedKey: true},
		SkipRunningCheck:         true,
		SkipLaunchAgentBootstrap: true,
		LostDeviceKey:            "device/lost-mac",
		Now:                      fixedNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	resumeReport, err := orch2.Preflight(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !resumeReport.Resuming || len(resumeReport.CompletedStages) != 3 {
		t.Fatalf("resumed preflight got resuming=%v completed=%v, want 3 completed stages", resumeReport.Resuming, resumeReport.CompletedStages)
	}
	res, err := orch2.Execute(ctx)
	if err != nil {
		t.Fatalf("resumed Execute failed: %v", err)
	}

	// Verify overall outcome, resume skipping, brew idempotency, settings pick, and files.
	if res.Outcome != backup_restore.OutcomeRestored {
		t.Fatalf("outcome = %q, want %q", res.Outcome, backup_restore.OutcomeRestored)
	}
	if runner.CountByName("brew") != brewCallsBeforeResume {
		t.Fatalf("brew ran again on resume: before=%d after=%d", brewCallsBeforeResume, runner.CountByName("brew"))
	}
	for i := range 3 {
		if !res.Stages[i].SkippedByResume {
			t.Fatalf("stage %s was not skipped on resume", res.Stages[i].Stage)
		}
	}
	for i := 3; i < 6; i++ {
		if res.Stages[i].SkippedByResume || res.Stages[i].Status != backup_restore.StageStatusCompleted {
			t.Fatalf("stage %s got skipped=%v status=%s, want fresh completed", res.Stages[i].Stage, res.Stages[i].SkippedByResume, res.Stages[i].Status)
		}
	}

	// Verify only the picked preference domain imported and LaunchAgent plist was written.
	var importedPicked, importedUnpicked bool
	for _, call := range runner.RecordedCalls() {
		if call.Name == "defaults" {
			joined := strings.Join(call.Args, " ")
			if strings.Contains(joined, "com.example.picked") {
				importedPicked = true
			}
			if strings.Contains(joined, "com.example.unpicked") {
				importedUnpicked = true
			}
		}
	}
	if !importedPicked || importedUnpicked {
		t.Fatalf("defaults import picked=%v unpicked=%v, want picked=true unpicked=false", importedPicked, importedUnpicked)
	}
	laPath := filepath.Join(targetHome, "Library", "LaunchAgents", "com.example.sync.plist")
	laInfo, err := os.Lstat(laPath)
	if err != nil || laInfo.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("LaunchAgent plist missing or symlink: err=%v mode=%v", err, laInfo)
	}

	// Verify Stage 5 personal files, symlink target, permissions, and Stage 6 repos.
	journal, err := os.ReadFile(filepath.Join(targetHome, "Documents", "journal.md"))
	if err != nil || string(journal) != "daily notes\n" {
		t.Fatalf("restored journal.md = %q err=%v", string(journal), err)
	}
	linkTarget, err := os.Readlink(filepath.Join(targetHome, "Documents", "latest.md"))
	if err != nil || linkTarget != "journal.md" {
		t.Fatalf("restored symlink = %q err=%v, want journal.md", linkTarget, err)
	}
	openReadme, err := os.ReadFile(filepath.Join(targetHome, "company", "repos", "open-repo", "README.md"))
	if err != nil || string(openReadme) != "open company repo\n" {
		t.Fatalf("restored open-space repo README = %q err=%v", string(openReadme), err)
	}
	standaloneFile, err := os.ReadFile(filepath.Join(targetHome, "src", "tool", "tool.txt"))
	if err != nil || string(standaloneFile) != "standalone pushed commit\n" {
		t.Fatalf("cloned standalone git checkout = %q err=%v", string(standaloneFile), err)
	}
	if len(res.ManualActions) == 0 || res.ManualActions[0].Category != "hardware_key" {
		t.Fatalf("expected hardware_key manual action from skipped secret, got %+v", res.ManualActions)
	}
}

// TestRestoreGracefulPartialWithClosedSpaceAndReopen proves that when one
// owning Space is closed, restore finishes Stages 1-5, open Spaces, and
// standalone Git checkouts cleanly, reports OutcomePartiallyRestored with the
// closed Space, and finishes to OutcomeRestored when that Space later reopens.
func TestRestoreGracefulPartialWithClosedSpaceAndReopen(t *testing.T) {
	// Build a fixture with one open Space and one closed Space.
	ctx := t.Context()
	fx := buildRestoreFixture(t, true)
	targetHome := filepath.Join(t.TempDir(), "partial-home")
	runner := newMacOSAndGitRunner(t)

	// Verify Preflight classifies the open and closed Spaces accurately.
	orch, err := backup_restore.NewOrchestrator(fx.source, backup_restore.Options{
		HomeDir:       targetHome,
		HostOS:        "linux",
		CommandRunner: runner,
		CrossSpace:    fx.crossSpace,
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := orch.Preflight(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.OpenSpaceFolders) != 1 || len(report.ClosedSpaceFolders) != 1 {
		t.Fatalf("preflight open=%d closed=%d, want 1 open and 1 closed", len(report.OpenSpaceFolders), len(report.ClosedSpaceFolders))
	}

	// Execute restore while closed-space is closed: all other stages and open-space succeed.
	res, err := orch.Execute(ctx)
	if err != nil {
		t.Fatalf("Execute with closed Space must not abort, got err: %v", err)
	}
	if res.Outcome != backup_restore.OutcomePartiallyRestored {
		t.Fatalf("outcome = %q, want %q", res.Outcome, backup_restore.OutcomePartiallyRestored)
	}
	if len(res.WaitingSpaces) != 1 || res.WaitingSpaces[0].SpaceID != "closed-space" {
		t.Fatalf("waiting spaces = %+v, want 1 waiting entry for closed-space", res.WaitingSpaces)
	}
	if _, err := os.ReadFile(filepath.Join(targetHome, "Documents", "journal.md")); err != nil {
		t.Fatalf("personal files must restore despite closed Space: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(targetHome, "company", "repos", "open-repo", "README.md")); err != nil {
		t.Fatalf("open Space repo must restore despite closed Space: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(targetHome, "src", "tool", "tool.txt")); err != nil {
		t.Fatalf("standalone Git checkout must restore despite closed Space: %v", err)
	}

	// Reopen closed-space (CompanyReopens in MacBackupJourney.tla) and rerun restore.
	fx.closedSpaceOpen.Store(true)
	res2, err := orch.Execute(ctx)
	if err != nil {
		t.Fatalf("Execute after closed Space reopened failed: %v", err)
	}
	if res2.Outcome != backup_restore.OutcomeRestored {
		t.Fatalf("outcome after reopen = %q, want %q", res2.Outcome, backup_restore.OutcomeRestored)
	}
	if len(res2.WaitingSpaces) != 0 {
		t.Fatalf("expected zero waiting spaces after reopen, got %+v", res2.WaitingSpaces)
	}
	for i := range 5 {
		if !res2.Stages[i].SkippedByResume {
			t.Fatalf("stage %s should be skipped on reopen resume", res2.Stages[i].Stage)
		}
	}
	reopenedReadme, err := os.ReadFile(filepath.Join(targetHome, "company", "repos", "secret-repo", "README.md"))
	if err != nil || string(reopenedReadme) != "reopened secret repo\n" {
		t.Fatalf("reopened Space README = %q err=%v", string(reopenedReadme), err)
	}
}

// TestRestoreDisplacedDotfilesBackupAndIdempotentResume proves that existing
// dotfiles in HomeDir are moved to a timestamped backup directory rather than
// overwritten, and resuming never re-displaces the freshly restored dotfiles.
func TestRestoreDisplacedDotfilesBackupAndIdempotentResume(t *testing.T) {
	// Pre-populate existing dotfiles inside targetHome.
	ctx := t.Context()
	fx := buildRestoreFixture(t, false)
	targetHome := filepath.Join(t.TempDir(), "dotfile-home")
	if err := os.MkdirAll(targetHome, 0o700); err != nil {
		t.Fatal(err)
	}
	oldZshrc := "export OLD_ZSH=1\n"
	if err := os.WriteFile(filepath.Join(targetHome, ".zshrc"), []byte(oldZshrc), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify Preflight reports .zshrc as displaced before anything is written.
	orch, err := backup_restore.NewOrchestrator(fx.source, backup_restore.Options{
		HomeDir:            targetHome,
		HostOS:             "linux",
		DisplacedTimestamp: "20261229-040000",
		CommandRunner:      newMacOSAndGitRunner(t),
		CrossSpace:         fx.crossSpace,
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := orch.Preflight(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.DisplacedDotfiles) != 1 || report.DisplacedDotfiles[0] != ".zshrc" {
		t.Fatalf("preflight DisplacedDotfiles = %v, want [.zshrc]", report.DisplacedDotfiles)
	}

	// Execute restore and verify the old .zshrc moved safely while the restored .zshrc landed.
	res, err := orch.Execute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.DisplacedFiles) != 1 || res.DisplacedFiles[0].OriginalRelPath != ".zshrc" {
		t.Fatalf("DisplacedFiles = %+v, want 1 entry for .zshrc", res.DisplacedFiles)
	}
	savedOld, err := os.ReadFile(res.DisplacedFiles[0].BackupPath)
	if err != nil || string(savedOld) != oldZshrc {
		t.Fatalf("displaced backup content = %q err=%v, want %q", string(savedOld), err, oldZshrc)
	}
	restoredZshrc, err := os.ReadFile(filepath.Join(targetHome, ".zshrc"))
	if err != nil || string(restoredZshrc) != "export RESTORED_ZSH=1\n" {
		t.Fatalf("restored .zshrc = %q err=%v", string(restoredZshrc), err)
	}

	// Re-run Execute to prove resume is idempotent and preserves the displaced backup untouched.
	res2, err := orch.Execute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Stages[2].SkippedByResume {
		t.Fatal("Stage 3 dotfiles should be skipped on idempotent rerun")
	}
	savedOldAfter, err := os.ReadFile(res.DisplacedFiles[0].BackupPath)
	if err != nil || string(savedOldAfter) != oldZshrc {
		t.Fatalf("displaced backup altered on rerun: %q err=%v", string(savedOldAfter), err)
	}
}

// TestRestoreRefusesSpacewaveAndPathTraversal ensures ~/.spacewave/ and
// path-escape entries are unconditionally rejected.
func TestRestoreRefusesSpacewaveAndPathTraversal(t *testing.T) {
	// Verify CleanHomeRelPath rejects ~/.spacewave/ and traversal segments.
	badPaths := []string{
		".spacewave",
		".spacewave/state.db",
		"../outside",
		"/etc/passwd",
		"a/../../b",
	}
	for _, p := range badPaths {
		if _, err := backup_restore.CleanHomeRelPath(p); err == nil {
			t.Errorf("CleanHomeRelPath(%q) succeeded, want error", p)
		}
	}
}

// restoreFixture bundles a real Phase 3 MountedBackup, open/closed Spaces, and
// a standalone Git repository for orchestrator tests.
type restoreFixture struct {
	// source is the WorldSource backed by a Phase 3 MountedBackup.
	source *backup_restore.WorldSource
	// crossSpace is the WorldCrossSpaceRestorer serving open-space and closed-space.
	crossSpace *backup_restore.WorldCrossSpaceRestorer
	// closedSpaceOpen toggles whether closed-space is accessible during tests.
	closedSpaceOpen *atomic.Bool
	// secretPlaintext is the sealed SSH key payload used to assert zero leakage.
	secretPlaintext string
}

// buildRestoreFixture constructs a real Mac backup snapshot, seals and writes
// it via Phase 3 space_backup.Pass to a mock Google Drive server, mounts it
// via space_backup_restore.Mount, and wires open and closed owning Spaces plus a real
// standalone Git remote.
func buildRestoreFixture(t *testing.T, includeClosedSpace bool) *restoreFixture {
	// Create a source home directory with personal files, symlink, dotfiles, and a standalone Git repo.
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	srcHome := filepath.Join(t.TempDir(), "src-home")
	if err := os.MkdirAll(filepath.Join(srcHome, "Documents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, "Documents", "journal.md"), []byte("daily notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("journal.md", filepath.Join(srcHome, "Documents", "latest.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, ".zshrc"), []byte("export RESTORED_ZSH=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bareRemote := createLocalBareGitRemote(t, "tool.txt", "standalone pushed commit\n")

	// Capture the source home into an in-memory Personal Backup World via BackupRunner.
	eng, segIdx, combined, tconf := newRestoreTestWorldEngine(t)
	runner := core_backup.NewBackupRunner(eng, segIdx, nil, nil)
	res, err := runner.Run(ctx, core_backup.RunOptions{
		HomeDir:         srcHome,
		MachineID:       "mac-1",
		MachineName:     "work-mac",
		PersonalSpaceID: "personal-backup",
		WorldSeqno:      5,
	})
	if err != nil {
		t.Fatalf("BackupRunner.Run failed: %v", err)
	}

	// Build a second immutable snapshot adding delegated Spaces, standalone Git, and secret keys.
	delegated := []*s4wave_backup.DelegatedFolder{
		{
			Path:      "company/repos/open-repo",
			Ref:       &s4wave_space.CrossSpaceRef{SpaceId: "open-space", ObjectKey: "repo/open"},
			GitBranch: "master",
		},
	}
	if includeClosedSpace {
		delegated = append(delegated, &s4wave_backup.DelegatedFolder{
			Path:      "company/repos/secret-repo",
			Ref:       &s4wave_space.CrossSpaceRef{SpaceId: "closed-space", ObjectKey: "repo/secret"},
			GitBranch: "master",
		})
	}
	snap2 := res.Snapshot.CloneVT()
	snap2.SnapshotId = "9999999999999999-000002-restore"
	snap2.DelegatedFolders = delegated
	snap2.GitCheckouts = []*s4wave_backup.GitCheckoutRecord{
		{
			Path:      "src/tool",
			RemoteUrl: bareRemote,
			Branch:    "master",
		},
	}
	snap2.SecretObjectKeys = []string{"secrets/ssh-personal"}
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		return s4wave_backup.CreateBackupSnapshot(ctx, ws, s4wave_backup.SnapshotObjectKey(snap2.GetSnapshotId()), snap2)
	}); err != nil {
		t.Fatal(err)
	}

	// Run a real Phase 3 space_backup.Pass to a mock Google Drive server and mount via Mount.
	rootRef := eng.GetRootRef()
	rootRef.TransformConf, rootRef.TransformConfRef = tconf.CloneVT(), nil
	priv, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	driveSrv := gdrivetest.New(t)
	driveClient, err := block_store_gdrive.NewClient(block_store_gdrive.Config{
		RootFolderID: driveSrv.RootID(),
		Endpoint:     driveSrv.URL(),
		HTTPClient:   driveSrv.HTTPClient(),
		MinBackoff:   time.Millisecond,
		MaxBackoff:   4 * time.Millisecond,
		MaxAttempts:  3,
	})
	if err != nil {
		t.Fatal(err)
	}
	packPrefix := space_backup.SpacePrefix("personal-backup")
	secretPlain := "-----BEGIN OPENSSH PRIVATE KEY-----\nSUPER-SECRET-TEST-KEY-MATERIAL\n-----END OPENSSH PRIVATE KEY-----\n"
	stateStore := store_kvtx_inmem.NewStore()
	pass := &space_backup.Pass{
		Log: le,
		Snapshot: &space_backup.Snapshot{
			World: &s4wave_world.WorldRootSnapshot{
				RootRef: rootRef,
				Seqno:   5,
			},
			Secrets: []*space_backup.SecretBackupEntry{
				{
					ObjectKey:   "secrets/ssh-personal",
					DisplayName: "id_ed25519",
					Kind:        "ssh_private_key",
					Payload:     &s4wave_secret.SecretPayload{Value: []byte(secretPlain), Version: 1},
				},
			},
			SkippedSecrets: []*space_backup.SkippedSecret{
				{
					ObjectKey:   "secrets/yubikey-hw",
					DisplayName: "YubiKey PIV",
					Kind:        "hardware_key",
					Reason:      "hardware-bound key cannot be copied off the lost Mac",
				},
			},
		},
		Source:      combined,
		Local:       stateStore,
		Destination: "drive/personal-backup",
		Prefix:      packPrefix,
		Open: func(_ context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
			ps := block_store_s3.NewPackStore(le, driveClient, "", packPrefix, &block_store_s3.PackStoreOptions{
				KeepPacks:  true,
				SoleWriter: true,
				Index:      index,
			})
			return ps, driveClient, ps.Close, nil
		},
		RootTypes: packcopy_world.RootTypes{
			unixfs_world.FSNodeTypeID:          unixfs_block.NewFSNodeBlock,
			s4wave_backup.MachineProfileTypeID: s4wave_backup.NewMachineProfileBlock,
			s4wave_backup.BackupSnapshotTypeID: s4wave_backup.NewBackupSnapshotBlock,
		},
		ProviderAccountID: "acct-1",
		EntityID:          "entity-1",
		Recipients:        []crypto.PubKey{pub},
	}
	out, err := pass.Run(ctx, nil)
	if err != nil {
		t.Fatalf("space_backup.Pass.Run failed: %v", err)
	}
	if out.Incomplete != nil {
		t.Fatalf("space_backup.Pass.Run incomplete: %+v", out.Incomplete)
	}
	mounted, err := space_backup_restore.Mount(ctx, le, driveClient, "", packPrefix, "", func(idx *space_backup.Index) (*space_backup.Snapshot, error) {
		return space_backup.Unseal(idx, []crypto.PrivKey{priv})
	})
	if err != nil {
		t.Fatalf("space_backup_restore.Mount failed: %v", err)
	}
	t.Cleanup(func() { _ = mounted.Close() })

	// Attach captured macOS artifacts (Brewfile, toolchain manifest, 2 preferences, 1 LaunchAgent).
	source := backup_restore.NewMountedBackupSource("personal-backup", snap2.GetSnapshotId(), mounted, le)
	pickedXML := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n" +
		"<plist version=\"1.0\"><dict><key>Theme</key><string>dark</string></dict></plist>\n"
	unpickedXML := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n" +
		"<plist version=\"1.0\"><dict><key>Theme</key><string>light</string></dict></plist>\n"
	laXML := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n" +
		"<plist version=\"1.0\"><dict><key>Label</key><string>com.example.sync</string></dict></plist>\n"
	source.SetMacOSArtifacts(
		"brew \"ripgrep\"\n",
		&backup_macos_toolchain.Manifest{
			Records: []backup_macos_toolchain.Record{
				{
					Kind:      backup_macos_toolchain.KindGo,
					Available: true,
					Version:   "1.26.0",
					Packages:  []backup_macos_toolchain.Package{{Name: "golang.org/x/tools/gopls"}},
				},
			},
		},
		[]backup_macos_preferences.Domain{
			{
				Scope:           backup_macos_preferences.ScopePortable,
				Domain:          "com.example.picked",
				DefaultSelected: true,
				XML:             []byte(pickedXML),
			},
			{
				Scope:           backup_macos_preferences.ScopePortable,
				Domain:          "com.example.unpicked",
				DefaultSelected: false,
				XML:             []byte(unpickedXML),
			},
		},
		[]backup_macos_launchagent.Agent{
			{
				Filename: "com.example.sync.plist",
				Label:    "com.example.sync",
				XML:      []byte(laXML),
			},
		},
	)

	// Create real owning-Space Worlds holding git/repo objects for open-space and closed-space.
	openEng := newGitRepoSpaceWorld(t, "repo/open", "README.md", "open company repo\n")
	closedEng := newGitRepoSpaceWorld(t, "repo/secret", "README.md", "reopened secret repo\n")
	closedOpen := &atomic.Bool{}
	crossSpace := backup_restore.NewWorldCrossSpaceRestorer(func(_ context.Context, spaceID string) (world.Engine, func(), error) {
		switch spaceID {
		case "open-space":
			return openEng, func() {}, nil
		case "closed-space":
			if !closedOpen.Load() {
				return nil, nil, errors.New("company administrator closed your access")
			}
			return closedEng, func() {}, nil
		default:
			return nil, nil, errors.New("unknown space")
		}
	}, le)
	return &restoreFixture{
		source:          source,
		crossSpace:      crossSpace,
		closedSpaceOpen: closedOpen,
		secretPlaintext: secretPlain,
	}
}

// newRestoreTestWorldEngine creates an encrypted in-memory World engine backed
// by a FileSegmentStore overlay so in-place backup captures resolve cleanly.
func newRestoreTestWorldEngine(t *testing.T) (*world_block.Engine, *block_store_filesegment.Index, block.StoreOps, *block_transform.Config) {
	// Configure an encrypted transform and FileSegmentStore overlay.
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	encConf := &transform_blockenc.Config{
		BlockEnc: blockenc.DefaultBlockEnc,
		Key:      bytes.Repeat([]byte{9}, 32),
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
	vol := block_mock.NewMockStore(0)
	combined := fss.Behind(vol)

	// Start the in-memory World engine over combined.
	rootCursor := bucket_lookup.NewCursor(ctx, nil, le, transform_all.BuildFactorySet(), combined, xfrm, nil, nil, tconf)
	eng, err := world_block.NewEngine(ctx, le, rootCursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, idx, combined, tconf
}

// newGitRepoSpaceWorld builds an in-memory Space World holding one git/repo
// object imported from a real local Git repository containing filename.
func newGitRepoSpaceWorld(t *testing.T, objectKey, filename, content string) *world_block.Engine {
	// Build a real local Git repo with one commit.
	t.Helper()
	ctx := t.Context()
	srcRepoDir := filepath.Join(t.TempDir(), "src-repo")
	srcRepo, err := git.PlainInit(srcRepoDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcRepoDir, filename), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := srcRepo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add(filename); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("initial commit", &git.CommitOptions{
		Author: &object.Signature{Name: "Test User", Email: "test@example.com", When: time.Unix(1700000200, 0)},
	}); err != nil {
		t.Fatal(err)
	}

	// Import the repository into a fresh Space World and register its git/repo type.
	eng, _, _, _ := newRestoreTestWorldEngine(t)
	ws := world.NewEngineWorldState(eng, true)
	repoRef, _, _, err := core_git.ImportLocalRepoToRef(ctx, ws, srcRepoDir)
	if err != nil {
		t.Fatalf("ImportLocalRepoToRef: %v", err)
	}
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, wtx world.WorldState) error {
		obj, err := wtx.CreateObject(ctx, objectKey, repoRef)
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, wtx, objectKey, git_block.RepoTypeID)
	}); err != nil {
		t.Fatal(err)
	}
	return eng
}

// createLocalBareGitRemote creates a real local bare Git repository with one
// committed file so Stage 6 ExecGitCloner exercises a real git clone.
func createLocalBareGitRemote(t *testing.T, filename, content string) string {
	// Initialize a temporary working repo, commit filename, and clone --bare.
	t.Helper()
	workDir := filepath.Join(t.TempDir(), "work")
	bareDir := filepath.Join(t.TempDir(), "remote.git")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit(workDir, "init", "-b", "master")
	if err := os.WriteFile(filepath.Join(workDir, filename), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(workDir, "add", filename)
	runGit(workDir, "commit", "-m", "initial")
	runGit(t.TempDir(), "clone", "--bare", workDir, bareDir)
	return bareDir
}

// newMacOSAndGitRunner returns a mock CommandRunner that mocks macOS tools
// (brew, go, defaults, launchctl) while delegating git commands to real git.
func newMacOSAndGitRunner(t *testing.T) *backup_macos_mock.CommandRunner {
	t.Helper()
	realRunner := backup_macos.NewExecCommandRunner()
	m := backup_macos_mock.NewCommandRunner("brew", "go", "defaults", "launchctl", "git")
	m.SetDefault(func(ctx context.Context, req backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		if req.Name == "git" {
			return realRunner.Run(ctx, req)
		}
		return backup_macos.CommandResult{ExitCode: 0}, nil
	})
	return m
}

// TestRestoreRefusesSpacewaveCaseInsensitiveAndSymlinkCheckpoint proves that
// .Spacewave/.SPACEWAVE paths and checkpoint paths resolving into ~/.spacewave
// through symlinks or mixed case are unconditionally refused.
func TestRestoreRefusesSpacewaveCaseInsensitiveAndSymlinkCheckpoint(t *testing.T) {
	// Verify CleanHomeRelPath rejects mixed-case .spacewave segments.
	for _, p := range []string{".Spacewave", ".Spacewave/foo", ".SPACEWAVE/state.json", ".sPaCeWaVe/db"} {
		if _, err := backup_restore.CleanHomeRelPath(p); err == nil {
			t.Errorf("CleanHomeRelPath(%q) succeeded, want ErrForbiddenPath", p)
		}
	}

	// Verify checkpoint paths inside .Spacewave or symlinked into .spacewave are rejected.
	ctx := t.Context()
	fx := buildRestoreFixture(t, false)
	targetHome := filepath.Join(t.TempDir(), "cp-guard-home")
	if err := os.MkdirAll(filepath.Join(targetHome, ".spacewave"), 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkToSW := filepath.Join(targetHome, "link-to-sw")
	if err := os.Symlink(filepath.Join(targetHome, ".spacewave"), symlinkToSW); err != nil {
		t.Fatal(err)
	}
	badCheckpoints := []string{
		filepath.Join(targetHome, ".Spacewave", "state.json"),
		filepath.Join(targetHome, ".SPACEWAVE", "state.json"),
		filepath.Join(symlinkToSW, "state.json"),
	}
	for _, badCP := range badCheckpoints {
		orch, err := backup_restore.NewOrchestrator(fx.source, backup_restore.Options{
			HomeDir:        targetHome,
			CheckpointPath: badCP,
			HostOS:         "linux",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := orch.Preflight(ctx); !errors.Is(err, backup_restore.ErrForbiddenPath) {
			t.Errorf("Preflight with checkpoint %q: got err=%v, want ErrForbiddenPath", badCP, err)
		}
	}
}

// TestRestoreDisplacesExistingSecretAndScrubsLiveBuffer proves that Stage 2
// backs up any pre-existing secret file instead of silently overwriting it,
// and that WorldSource.ReadSecret scrubs the live secret payload buffer.
func TestRestoreDisplacesExistingSecretAndScrubsLiveBuffer(t *testing.T) {
	// Pre-populate an existing SSH key file in targetHome.
	ctx := t.Context()
	fx := buildRestoreFixture(t, false)
	targetHome := filepath.Join(t.TempDir(), "secret-displace-home")
	if err := os.MkdirAll(filepath.Join(targetHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldKey := "OLD-LOCAL-SSH-KEY-CONTENT\n"
	sshPath := filepath.Join(targetHome, ".ssh", "id_ed25519")
	if err := os.WriteFile(sshPath, []byte(oldKey), 0o600); err != nil {
		t.Fatal(err)
	}

	// Execute restore and verify the old SSH key moved safely into DisplacedBackupDir.
	orch, err := backup_restore.NewOrchestrator(fx.source, backup_restore.Options{
		HomeDir:            targetHome,
		HostOS:             "linux",
		DisplacedTimestamp: "20261229-043500",
		CommandRunner:      newMacOSAndGitRunner(t),
		CrossSpace:         fx.crossSpace,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := orch.Execute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var displacedSecret string
	for _, d := range res.DisplacedFiles {
		if d.OriginalRelPath == ".ssh/id_ed25519" {
			displacedSecret = d.BackupPath
		}
	}
	if displacedSecret == "" {
		t.Fatalf("expected displaced backup record for .ssh/id_ed25519, got %+v", res.DisplacedFiles)
	}
	gotOld, err := os.ReadFile(displacedSecret)
	if err != nil || string(gotOld) != oldKey {
		t.Fatalf("displaced SSH key = %q err=%v, want %q", string(gotOld), err, oldKey)
	}
	gotNew, err := os.ReadFile(sshPath)
	if err != nil || string(gotNew) != fx.secretPlaintext {
		t.Fatalf("restored SSH key mismatch: err=%v", err)
	}

	// Verify WorldSource.ReadSecret scrubs the live callback's payload buffer.
	liveBuf := []byte("LIVE-SECRET-BUFFER-TO-SCRUB")
	eng, _, _, _ := newRestoreTestWorldEngine(t)
	liveSrc := backup_restore.NewWorldSource("personal-backup", "", eng, nil)
	liveSrc.SetSecretReader(func(_ context.Context, _ string) ([]byte, error) {
		return liveBuf, nil
	})
	cloned, err := liveSrc.ReadSecret(ctx, "secrets/live")
	if err != nil {
		t.Fatal(err)
	}
	if string(cloned) != "LIVE-SECRET-BUFFER-TO-SCRUB" {
		t.Fatalf("cloned secret = %q, want original payload", string(cloned))
	}
	for i, b := range liveBuf {
		if b != 0 {
			t.Fatalf("live secret buffer byte %d was not scrubbed: got %d", i, b)
		}
	}
}

// TestRestoreStage6StagingFailureAndPreexistingDirDisplacement proves that a
// failed Stage 6 clone leaves no partial debris and does not displace existing
// files, while a resumed Stage 6 displaces the pre-existing directory safely
// and installs the cloned repo atomically.
func TestRestoreStage6StagingFailureAndPreexistingDirDisplacement(t *testing.T) {
	// Pre-populate an existing directory at src/tool and company/repos/open-repo.
	ctx := t.Context()
	fx := buildRestoreFixture(t, false)
	targetHome := filepath.Join(t.TempDir(), "stage6-recover-home")
	oldToolDir := filepath.Join(targetHome, "src", "tool")
	if err := os.MkdirAll(oldToolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldToolDir, "old-local.txt"), []byte("keep-me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldOpenDir := filepath.Join(targetHome, "company", "repos", "open-repo")
	if err := os.MkdirAll(oldOpenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldOpenDir, "old-open.txt"), []byte("keep-open\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Run 1: Stage 6 Git clone fails mid-clone; src/tool must stay untouched with zero staging debris.
	runner := newMacOSAndGitRunner(t)
	flakyCloner := &failOnceGitCloner{inner: backup_restore.NewExecGitCloner(runner)}
	orch, err := backup_restore.NewOrchestrator(fx.source, backup_restore.Options{
		HomeDir:            targetHome,
		HostOS:             "linux",
		DisplacedTimestamp: "20261229-043600",
		CommandRunner:      runner,
		CrossSpace:         fx.crossSpace,
		GitCloner:          flakyCloner,
	})
	if err != nil {
		t.Fatal(err)
	}
	res1, err := orch.Execute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res1.Outcome != backup_restore.OutcomePartiallyRestored {
		t.Fatalf("after failed Stage 6 clone: outcome = %q, want %q", res1.Outcome, backup_restore.OutcomePartiallyRestored)
	}
	if data, err := os.ReadFile(filepath.Join(oldToolDir, "old-local.txt")); err != nil || string(data) != "keep-me\n" {
		t.Fatalf("pre-existing src/tool must remain untouched after failed clone: %q err=%v", string(data), err)
	}
	if matches, _ := filepath.Glob(filepath.Join(targetHome, "src", ".spacewave-*")); len(matches) != 0 {
		t.Fatalf("staging debris left after failed clone: %v", matches)
	}

	// Run 2: Resume succeeds, displacing old src/tool into DisplacedBackupDir and installing the clone.
	res2, err := orch.Execute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Outcome != backup_restore.OutcomeRestored {
		t.Fatalf("after resumed Stage 6 clone: outcome = %q, want %q", res2.Outcome, backup_restore.OutcomeRestored)
	}
	if data, err := os.ReadFile(filepath.Join(oldToolDir, "tool.txt")); err != nil || string(data) != "standalone pushed commit\n" {
		t.Fatalf("cloned src/tool/tool.txt = %q err=%v", string(data), err)
	}
	displacedTool := filepath.Join(res2.DisplacedBackupDir, "src", "tool", "old-local.txt")
	if data, err := os.ReadFile(displacedTool); err != nil || string(data) != "keep-me\n" {
		t.Fatalf("displaced src/tool/old-local.txt = %q err=%v", string(data), err)
	}
	displacedOpen := filepath.Join(res2.DisplacedBackupDir, "company", "repos", "open-repo", "old-open.txt")
	if data, err := os.ReadFile(displacedOpen); err != nil || string(data) != "keep-open\n" {
		t.Fatalf("displaced open-repo/old-open.txt = %q err=%v", string(data), err)
	}
}

// TestRestoreSingleFileAtomicOverReadOnlyTarget proves that restoring a single
// regular UnixFS file replaces an existing read-only (0400) file atomically.
func TestRestoreSingleFileAtomicOverReadOnlyTarget(t *testing.T) {
	// Pre-create a read-only 0400 file at destPath and restore .zshrc over it.
	ctx := t.Context()
	fx := buildRestoreFixture(t, false)
	snap, err := fx.source.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var zshFolder *s4wave_backup.CapturedFolder
	for _, cf := range snap.GetCapturedFolders() {
		if cf.GetPath() == ".zshrc" {
			zshFolder = cf
			break
		}
	}
	if zshFolder == nil {
		t.Fatal("fixture snapshot missing .zshrc captured folder")
	}
	destPath := filepath.Join(t.TempDir(), ".zshrc")
	if err := os.WriteFile(destPath, []byte("read-only-old\n"), 0o400); err != nil {
		t.Fatal(err)
	}

	// Restore over the 0400 read-only target and verify exact replacement.
	if err := fx.source.RestoreUnixFS(ctx, zshFolder.GetUnixfsObjectKey(), zshFolder.GetUnixfsSubpath(), destPath); err != nil {
		t.Fatalf("RestoreUnixFS over read-only 0400 target failed: %v", err)
	}
	got, err := os.ReadFile(destPath)
	if err != nil || string(got) != "export RESTORED_ZSH=1\n" {
		t.Fatalf("restored file = %q err=%v", string(got), err)
	}
}
