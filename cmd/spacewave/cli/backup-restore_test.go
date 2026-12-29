//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	core_backup "github.com/s4wave/spacewave/core/backup"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_macos_mock "github.com/s4wave/spacewave/core/backup/macos/mock"
	backup_restore "github.com/s4wave/spacewave/core/backup/restore"
	core_git "github.com/s4wave/spacewave/core/git"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	git_block "github.com/s4wave/spacewave/db/git/block"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/sirupsen/logrus"
)

// TestBackupRestoreCLIDryRunAndDeclineWriteNothing verifies that --dry-run and
// declining the interactive checklist prompt print the preflight checklist and
// write zero files to the target home directory.
func TestBackupRestoreCLIDryRunAndDeclineWriteNothing(t *testing.T) {
	// Prepare a live backup World source with one open and one closed Space.
	fx := buildCLIRestoreFixture(t, true)
	targetHome := filepath.Join(t.TempDir(), "dry-run-home")

	// Run --dry-run and verify checklist output with zero disk writes.
	var dryOut bytes.Buffer
	err := runBackupRestoreCLI(t, fx, nil, &dryOut, "", nil,
		"--space", "personal-backup",
		"--target-home", targetHome,
		"--lost-device", "device/old-mac",
		"--dry-run",
	)
	if err != nil {
		t.Fatalf("--dry-run failed: %v", err)
	}
	if _, statErr := os.Lstat(targetHome); !os.IsNotExist(statErr) {
		t.Fatalf("--dry-run created targetHome; statErr=%v", statErr)
	}
	got := dryOut.String()
	for _, want := range []string{"Mac Restore Preflight Checklist", "closed-space", "device/old-mac", "Dry run: no files were written."} {
		if !strings.Contains(got, want) {
			t.Fatalf("--dry-run output missing %q:\n%s", want, got)
		}
	}

	// Run interactively and answer "n" to the checklist prompt; zero files must be written.
	var declineOut bytes.Buffer
	err = runBackupRestoreCLI(t, fx, nil, &declineOut, "n\n", nil,
		"--space", "personal-backup",
		"--target-home", targetHome,
	)
	if err != nil {
		t.Fatalf("interactive decline failed: %v", err)
	}
	if _, statErr := os.Lstat(targetHome); !os.IsNotExist(statErr) {
		t.Fatalf("declined restore created targetHome; statErr=%v", statErr)
	}
	if !strings.Contains(declineOut.String(), "Restore cancelled; no files were written.") {
		t.Fatalf("expected cancellation message, got:\n%s", declineOut.String())
	}
}

// TestBackupRestoreCLIInterruptResumeDisplacedAndRetirePrompt proves the full
// CLI flow: displaced dotfile backup, interrupted mid-restore resume, graceful
// partial restore with a closed Space, and interactive lost-Device retirement
// prompt (never auto-deleting when declined, retiring when approved).
func TestBackupRestoreCLIInterruptResumeDisplacedAndRetirePrompt(t *testing.T) {
	// Pre-populate an existing .zshrc in targetHome to verify displaced-file backup.
	fx := buildCLIRestoreFixture(t, true)
	targetHome := filepath.Join(t.TempDir(), "cli-home")
	if err := os.MkdirAll(targetHome, 0o700); err != nil {
		t.Fatal(err)
	}
	oldZsh := "export ORIGINAL_LOCAL_ZSH=1\n"
	if err := os.WriteFile(filepath.Join(targetHome, ".zshrc"), []byte(oldZsh), 0o600); err != nil {
		t.Fatal(err)
	}

	// First run: interrupt cleanly after Stage 3 (dotfiles) via afterStage hook.
	retirer := &fakeDeviceRetirer{}
	var out1 bytes.Buffer
	err := runBackupRestoreCLI(t, fx, retirer, &out1, "", func(stage backup_restore.StageID) error {
		if stage == backup_restore.StageDotfiles {
			return errors.New("simulated CLI Ctrl-C after stage 3")
		}
		return nil
	},
		"--space", "personal-backup",
		"--target-home", targetHome,
		"--lost-device", "device/old-mac",
		"--yes",
	)
	if err == nil || !strings.Contains(err.Error(), "simulated CLI Ctrl-C") {
		t.Fatalf("expected interrupted CLI error, got %v", err)
	}
	if retirer.Count() != 0 {
		t.Fatalf("lost Device must not be retired on interrupted run; count=%d", retirer.Count())
	}

	// Second run: resume with closed-space still closed, and answer "n" to retire prompt.
	var out2 bytes.Buffer
	err = runBackupRestoreCLI(t, fx, retirer, &out2, "n\n", nil,
		"--space", "personal-backup",
		"--target-home", targetHome,
		"--lost-device", "device/old-mac",
		"--yes",
	)
	if err != nil {
		t.Fatalf("resumed partial CLI restore failed: %v", err)
	}
	if retirer.Count() != 0 {
		t.Fatalf("lost Device must not be retired when user answers n; count=%d", retirer.Count())
	}
	s2 := out2.String()
	for _, want := range []string{"Partially restored", "closed-space", "Lost Device left active"} {
		if !strings.Contains(s2, want) {
			t.Fatalf("partial restore output missing %q:\n%s", want, s2)
		}
	}

	// Confirm personal files, 0600 SSH key, displaced dotfile backup, and open-space repo arrived.
	if data, err := os.ReadFile(filepath.Join(targetHome, "Documents", "journal.md")); err != nil || string(data) != "cli journal\n" {
		t.Fatalf("restored journal.md = %q err=%v", string(data), err)
	}
	sshInfo, err := os.Lstat(filepath.Join(targetHome, ".ssh", "id_ed25519"))
	if err != nil || sshInfo.Mode().Perm() != 0o600 {
		t.Fatalf("SSH key missing or bad perms: err=%v info=%v", err, sshInfo)
	}
	if data, err := os.ReadFile(filepath.Join(targetHome, ".zshrc")); err != nil || string(data) != "export CLI_RESTORED_ZSH=1\n" {
		t.Fatalf("restored .zshrc = %q err=%v", string(data), err)
	}
	displacedMatches, err := filepath.Glob(filepath.Join(targetHome, ".spacewave-restore-displaced", "*", ".zshrc"))
	if err != nil || len(displacedMatches) != 1 {
		t.Fatalf("expected 1 displaced .zshrc backup, got %v err=%v", displacedMatches, err)
	}
	if oldData, err := os.ReadFile(displacedMatches[0]); err != nil || string(oldData) != oldZsh {
		t.Fatalf("displaced .zshrc backup content = %q err=%v", string(oldData), err)
	}
	if data, err := os.ReadFile(filepath.Join(targetHome, "company", "repos", "open-repo", "README.md")); err != nil || string(data) != "open repo\n" {
		t.Fatalf("open Space repo README = %q err=%v", string(data), err)
	}

	// Third run: reopen closed-space, approve checklist ("y") and approve retire ("y").
	fx.closedOpen.Store(true)
	var out3 bytes.Buffer
	err = runBackupRestoreCLI(t, fx, retirer, &out3, "y\ny\n", nil,
		"--space", "personal-backup",
		"--target-home", targetHome,
		"--lost-device", "device/old-mac",
	)
	if err != nil {
		t.Fatalf("reopen CLI restore failed: %v", err)
	}
	if retirer.Count() != 1 {
		t.Fatalf("expected 1 RetireDevice call after y confirmation, got %d", retirer.Count())
	}
	retiredSpace, retiredKey := retirer.Last()
	if retiredSpace != "personal-backup" || retiredKey != "device/old-mac" {
		t.Fatalf("RetireDevice(%q, %q), want (personal-backup, device/old-mac)", retiredSpace, retiredKey)
	}
	if data, err := os.ReadFile(filepath.Join(targetHome, "company", "repos", "closed-repo", "README.md")); err != nil || string(data) != "closed repo\n" {
		t.Fatalf("reopened closed-space repo README = %q err=%v", string(data), err)
	}
}

// cliRestoreFixture holds a live WorldSource and CrossSpaceRestorer for CLI tests.
type cliRestoreFixture struct {
	// source is the backup WorldSource.
	source *backup_restore.WorldSource
	// crossSpace serves open-space and toggleable closed-space.
	crossSpace *backup_restore.WorldCrossSpaceRestorer
	// closedOpen toggles whether closed-space is accessible.
	closedOpen *atomic.Bool
	// runner mocks macOS commands while running real git.
	runner *backup_macos_mock.CommandRunner
}

// runBackupRestoreCLI executes the backup restore command with injected runtime seams.
func runBackupRestoreCLI(
	t *testing.T,
	fx *cliRestoreFixture,
	retirer backup_restore.DeviceRetirer,
	out *bytes.Buffer,
	stdinText string,
	afterStage func(stage backup_restore.StageID) error,
	flags ...string,
) error {
	// Wire backupRestoreArgs with in-memory I/O and the test fixture runtime.
	t.Helper()
	args := &backupRestoreArgs{
		in:  strings.NewReader(stdinText),
		out: out,
		openRuntime: func(_ context.Context, _ *cli.Context) (*backupRestoreRuntime, error) {
			return &backupRestoreRuntime{
				source:     fx.source,
				crossSpace: fx.crossSpace,
				retirer:    retirer,
				runner:     fx.runner,
				hostOS:     "linux",
				afterStage: afterStage,
				release:    func() {},
			}, nil
		},
	}
	app := &cli.App{
		Name:   "spacewave",
		Writer: out,
		Commands: []*cli.Command{
			{
				Name:        "backup",
				Subcommands: []*cli.Command{args.command()},
			},
		},
	}
	return app.RunContext(t.Context(), append([]string{"spacewave", "backup", "restore"}, flags...))
}

// buildCLIRestoreFixture constructs a real in-memory backup World with
// personal files, dotfiles, a secret object, open/closed Spaces, and a local
// bare Git remote.
func buildCLIRestoreFixture(t *testing.T, includeClosed bool) *cliRestoreFixture {
	// Prepare a source home directory with personal files and a dotfile.
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	srcHome := filepath.Join(t.TempDir(), "src-home")
	if err := os.MkdirAll(filepath.Join(srcHome, "Documents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, "Documents", "journal.md"), []byte("cli journal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, ".zshrc"), []byte("export CLI_RESTORED_ZSH=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bareRemote := createCLIBareGitRemote(t)

	// Capture the source home into a Personal Backup Space World.
	eng, segIdx := newCLITestWorldEngine(t)
	runner := core_backup.NewBackupRunner(eng, segIdx, nil, nil)
	res, err := runner.Run(ctx, core_backup.RunOptions{
		HomeDir:         srcHome,
		MachineID:       "mac-1",
		MachineName:     "work-mac",
		PersonalSpaceID: "personal-backup",
		WorldSeqno:      3,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Write a Secret metadata object and a snapshot referencing it plus open/closed Spaces.
	delegated := []*s4wave_backup.DelegatedFolder{
		{
			Path:      "company/repos/open-repo",
			Ref:       &s4wave_space.CrossSpaceRef{SpaceId: "open-space", ObjectKey: "repo/open"},
			GitBranch: "master",
		},
	}
	if includeClosed {
		delegated = append(delegated, &s4wave_backup.DelegatedFolder{
			Path:      "company/repos/closed-repo",
			Ref:       &s4wave_space.CrossSpaceRef{SpaceId: "closed-space", ObjectKey: "repo/closed"},
			GitBranch: "master",
		})
	}
	snap := res.Snapshot.CloneVT()
	snap.SnapshotId = "9999999999999999-000002-cli"
	snap.DelegatedFolders = delegated
	snap.GitCheckouts = []*s4wave_backup.GitCheckoutRecord{
		{Path: "src/cli-tool", RemoteUrl: bareRemote, Branch: "master"},
	}
	snap.SecretObjectKeys = []string{"secrets/ssh-cli"}
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, "secrets/ssh-cli", func(bcs *block.Cursor) error {
			bcs.SetBlock(&s4wave_secret.Secret{
				DisplayName: "id_ed25519",
				Kind:        "ssh_private_key",
			}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, ws, "secrets/ssh-cli", s4wave_secret.SecretTypeID); err != nil {
			return err
		}
		return s4wave_backup.CreateBackupSnapshot(ctx, ws, s4wave_backup.SnapshotObjectKey(snap.GetSnapshotId()), snap)
	}); err != nil {
		t.Fatal(err)
	}

	// Wire WorldSource with Session secret payload readback and open/closed Spaces.
	src := backup_restore.NewWorldSource("personal-backup", snap.GetSnapshotId(), eng, le)
	src.SetSecretReader(func(_ context.Context, objectKey string) ([]byte, error) {
		if objectKey == "secrets/ssh-cli" {
			return []byte("CLI-SSH-PRIVATE-KEY-BYTES\n"), nil
		}
		return nil, errors.New("secret not found")
	})
	openEng := newCLIGitSpaceWorld(t, "repo/open", "README.md", "open repo\n")
	closedEng := newCLIGitSpaceWorld(t, "repo/closed", "README.md", "closed repo\n")
	closedOpen := &atomic.Bool{}
	crossSpace := backup_restore.NewWorldCrossSpaceRestorer(func(_ context.Context, spaceID string) (world.Engine, func(), error) {
		switch spaceID {
		case "open-space":
			return openEng, func() {}, nil
		case "closed-space":
			if !closedOpen.Load() {
				return nil, nil, errors.New("company Space is closed")
			}
			return closedEng, func() {}, nil
		default:
			return nil, nil, errors.New("unknown Space")
		}
	}, le)
	realRunner := backup_macos.NewExecCommandRunner()
	mockRunner := backup_macos_mock.NewCommandRunner("git")
	mockRunner.SetDefault(func(ctx context.Context, req backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
		return realRunner.Run(ctx, req)
	})
	return &cliRestoreFixture{
		source:     src,
		crossSpace: crossSpace,
		closedOpen: closedOpen,
		runner:     mockRunner,
	}
}

// newCLITestWorldEngine creates an encrypted in-memory World engine with FileSegmentStore.
func newCLITestWorldEngine(t *testing.T) (*world_block.Engine, *block_store_filesegment.Index) {
	// Configure an encrypted transform and in-memory FileSegmentStore overlay.
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	encConf := &transform_blockenc.Config{
		BlockEnc: blockenc.DefaultBlockEnc,
		Key:      bytes.Repeat([]byte{5}, 32),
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
	combined := fss.Behind(block_mock.NewMockStore(0))

	// Open the World engine over combined.
	rootCursor := bucket_lookup.NewCursor(ctx, nil, le, transform_all.BuildFactorySet(), combined, xfrm, nil, nil, tconf)
	eng, err := world_block.NewEngine(ctx, le, rootCursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, idx
}

// newCLIGitSpaceWorld builds an in-memory Space World holding one git/repo object.
func newCLIGitSpaceWorld(t *testing.T, objectKey, filename, content string) *world_block.Engine {
	// Create a local Git repository with one commit.
	t.Helper()
	ctx := t.Context()
	srcDir := filepath.Join(t.TempDir(), "src")
	repo, err := git.PlainInit(srcDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, filename), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add(filename); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("init", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Unix(1700000100, 0)},
	}); err != nil {
		t.Fatal(err)
	}

	// Import the local Git repository into a Space World.
	eng, _ := newCLITestWorldEngine(t)
	ws := world.NewEngineWorldState(eng, true)
	repoRef, _, _, err := core_git.ImportLocalRepoToRef(ctx, ws, srcDir)
	if err != nil {
		t.Fatal(err)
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

// createCLIBareGitRemote creates a local bare Git repository for CLI Stage 6 clone tests.
func createCLIBareGitRemote(t *testing.T) string {
	// Initialize a temporary working repo, commit one file, and clone --bare.
	t.Helper()
	workDir := filepath.Join(t.TempDir(), "work")
	bareDir := filepath.Join(t.TempDir(), "bare.git")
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
	if err := os.WriteFile(filepath.Join(workDir, "cli.txt"), []byte("cli tool\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(workDir, "add", "cli.txt")
	runGit(workDir, "commit", "-m", "init")
	runGit(t.TempDir(), "clone", "--bare", workDir, bareDir)
	return bareDir
}
