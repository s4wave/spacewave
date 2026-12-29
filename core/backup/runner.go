package core_backup

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	backup_gitscan "github.com/s4wave/spacewave/core/backup/gitscan"
	"github.com/s4wave/spacewave/db/block"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/unixfs/folder"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// DefaultLiveFilesObjectKey is the working UnixFS object updated in place by
// FolderLink before each snapshot clones its root BlockRef.
const DefaultLiveFilesObjectKey = "backup/live/files"

// BackupRunner executes a Mac backup pass inside a Personal Backup Space:
// classifying the home directory, enforcing ~/.spacewave/ exclusion,
// delegating other-Space folders with zero foreign bytes copied, capturing
// personal folders in place, scanning Git checkouts with bounded concurrency,
// and sealing an immutable BackupSnapshot under the current World root.
type BackupRunner struct {
	// eng is the Personal Backup Space World engine.
	eng world.Engine
	// idx is the local SegmentIndex backing in-place FileSegmentStore reads.
	idx *block_store_filesegment.Index
	// classifier classifies home-directory entries into FolderRules.
	classifier *Classifier
	// scanner inspects Git checkouts and .gitmodules submodules.
	scanner *backup_gitscan.Scanner
	// seq monotonically distinguishes snapshots created within the same millisecond.
	seq atomic.Uint64
}

// NewBackupRunner constructs a BackupRunner over eng and idx.
func NewBackupRunner(
	eng world.Engine,
	idx *block_store_filesegment.Index,
	classifier *Classifier,
	scanner *backup_gitscan.Scanner,
) *BackupRunner {
	if classifier == nil {
		classifier = NewClassifier()
	}
	if scanner == nil {
		scanner = backup_gitscan.NewScanner(nil)
	}
	return &BackupRunner{
		eng:        eng,
		idx:        idx,
		classifier: classifier,
		scanner:    scanner,
	}
}

// Run executes one complete Mac backup pass and persists both
// backup/machine-profile and an immutable backup/snapshot under the current
// World root.
func (r *BackupRunner) Run(ctx context.Context, opts RunOptions) (*RunResult, error) {
	// Validate required dependencies and resolve the home directory.
	if r.eng == nil || r.idx == nil {
		return nil, errors.New("backup runner requires world engine and segment index")
	}
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, ErrHomeDirRequired
	}
	absHome, err := filepath.Abs(opts.HomeDir)
	if err != nil {
		return nil, errors.Wrap(err, "resolve home directory")
	}

	// Resolve clock, World object keys, and forbidden Spacewave state roots.
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	profileKey := cmp.Or(strings.TrimSpace(opts.ProfileObjectKey), s4wave_backup.DefaultMachineProfileKey)
	liveFilesKey := cmp.Or(strings.TrimSpace(opts.LiveFilesObjectKey), DefaultLiveFilesObjectKey)
	machineID := cmp.Or(strings.TrimSpace(opts.MachineID), "machine")
	forbidden := buildForbiddenRoots(absHome, opts.Classify.ExtraForbiddenRoots)

	// Load any existing MachineProfile and classify homeDir.
	ws := world.NewEngineWorldState(r.eng, true)
	existingProfile, err := s4wave_backup.ReadMachineProfile(ctx, ws, profileKey)
	if err != nil {
		return nil, err
	}
	classifyOpts := opts.Classify
	if classifyOpts.ExistingProfile == nil {
		classifyOpts.ExistingProfile = existingProfile
	}
	if classifyOpts.PersonalSpaceID == "" {
		classifyOpts.PersonalSpaceID = opts.PersonalSpaceID
	}
	rules, err := r.classifier.Classify(ctx, absHome, classifyOpts)
	if err != nil {
		return nil, err
	}

	// Persist the updated MachineProfile to the Personal Backup Space.
	profile := buildMachineProfile(existingProfile, machineID, opts.MachineName, absHome, rules, now)
	if err := s4wave_backup.WriteMachineProfile(ctx, ws, profileKey, profile); err != nil {
		return nil, err
	}

	// Ensure the live UnixFS object exists before capturing personal folders.
	if err := r.ensureLiveUnixFS(ctx, ws, liveFilesKey, now); err != nil {
		return nil, err
	}

	// Build defense-in-depth FolderLink exclusions covering HomeDir/.spacewave,
	// ExtraForbiddenRoots, and every delegated or non-personal FolderRule path.
	flOpts := defaultFolderLinkOptions(opts.FolderLinkOptions)
	flOpts.HomeDir = absHome
	flOpts.ExtraForbiddenRoots = collectNonPersonalForbiddenPaths(absHome, forbidden, profile.GetFolders(), flOpts.ExtraForbiddenRoots)

	// Capture only PERSONAL_FILES and DOTFILES in place while collecting
	// delegated Space folders, Git scan targets, and skipped entries.
	var capturedRules []*s4wave_backup.FolderRule
	var skipped []*s4wave_backup.SkippedEntry
	var gitTargets []backup_gitscan.ScanTarget
	staticDelegated := make(map[string]*s4wave_backup.DelegatedFolder)
	for _, rule := range profile.GetFolders() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel := rule.GetPath()
		absPath := filepath.Join(absHome, filepath.FromSlash(rel))

		// Unconditionally refuse ~/.spacewave/ and any forbidden state path.
		if folder.IsForbiddenPath(absPath, forbidden) || rel == ".spacewave" || strings.HasPrefix(rel, ".spacewave/") {
			skipped = append(skipped, &s4wave_backup.SkippedEntry{
				Path:        rel,
				Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE,
				Reason:      cmp.Or(rule.GetReason(), "Spacewave state directory"),
			})
			continue
		}

		switch rule.GetDisposition() {
		case s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES,
			s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES:
			if err := r.capturePathInPlace(ctx, ws, liveFilesKey, rel, absPath, flOpts, now); err != nil {
				return nil, errors.Wrapf(err, "capture %q", rel)
			}
			capturedRules = append(capturedRules, rule)

		case s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE:
			// Zero foreign bytes copied: record only the CrossSpaceRef and scan
			// Git metadata when the delegated path is a Git checkout.
			ref := rule.GetCrossSpaceRef()
			if ref != nil {
				staticDelegated[rel] = &s4wave_backup.DelegatedFolder{
					Path:         rel,
					Ref:          ref.CloneVT(),
					GitRemoteUrl: rule.GetGitRemoteUrl(),
				}
			}
			if _, isGit, err := backup_gitscan.ReadGitConfigRemotes(absPath); err == nil && isGit {
				gitTargets = append(gitTargets, backup_gitscan.ScanTarget{
					RelPath:       rel,
					AbsPath:       absPath,
					KnownSpaceRef: ref,
				})
			}

		case s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_GIT_CHECKOUT:
			if _, isGit, err := backup_gitscan.ReadGitConfigRemotes(absPath); err == nil && isGit {
				gitTargets = append(gitTargets, backup_gitscan.ScanTarget{
					RelPath: rel,
					AbsPath: absPath,
				})
			}

		case s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE,
			s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_NEEDS_CHOICE:
			skipped = append(skipped, &s4wave_backup.SkippedEntry{
				Path:        rel,
				Disposition: rule.GetDisposition(),
				Reason:      rule.GetReason(),
			})
		}
	}

	// Scan all Git checkouts and .gitmodules submodules with bounded concurrency.
	scanOpts := opts.GitScan
	if scanOpts.PersonalSpaceID == "" {
		scanOpts.PersonalSpaceID = opts.PersonalSpaceID
	}
	scanRes, err := r.scanner.Scan(ctx, absHome, gitTargets, scanOpts)
	if err != nil {
		return nil, err
	}

	// Merge static CrossSpaceRef delegations with Git-enriched delegations.
	for _, scanned := range scanRes.Delegated {
		staticDelegated[scanned.GetPath()] = scanned
	}
	delegated := make([]*s4wave_backup.DelegatedFolder, 0, len(staticDelegated))
	for _, df := range staticDelegated {
		delegated = append(delegated, df)
	}
	slices.SortFunc(delegated, func(a, b *s4wave_backup.DelegatedFolder) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	slices.SortFunc(skipped, func(a, b *s4wave_backup.SkippedEntry) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})

	// Mint a unique monotonically sortable snapshot ID and seal the immutable
	// UnixFS tree pointer and BackupSnapshot object in one write transaction.
	snapshotID := r.nextSnapshotID(now)
	snapshotKey := s4wave_backup.SnapshotObjectKey(snapshotID)
	snapshotFilesKey := s4wave_backup.SnapshotFilesObjectKey(snapshotID)
	captured := make([]*s4wave_backup.CapturedFolder, 0, len(capturedRules))
	for _, rule := range capturedRules {
		captured = append(captured, &s4wave_backup.CapturedFolder{
			Path:            rule.GetPath(),
			Disposition:     rule.GetDisposition(),
			UnixfsObjectKey: snapshotFilesKey,
			UnixfsSubpath:   rule.GetPath(),
		})
	}
	snapshot := &s4wave_backup.BackupSnapshot{
		SnapshotId:       snapshotID,
		ProfileObjectKey: profileKey,
		MachineId:        profile.GetMachineId(),
		MachineName:      profile.GetMachineName(),
		CreatedUnixMs:    now.UnixMilli(),
		WorldSeqno:       opts.WorldSeqno,
		CapturedFolders:  captured,
		DelegatedFolders: delegated,
		GitCheckouts:     scanRes.Checkouts,
		GitWarnings:      scanRes.Warnings,
		Skipped:          skipped,
		SecretObjectKeys: slices.Clone(profile.GetSecretObjectKeys()),
	}
	if err := r.sealSnapshot(ctx, liveFilesKey, snapshotFilesKey, snapshotKey, snapshot); err != nil {
		return nil, err
	}
	return &RunResult{
		Profile:                profile,
		Snapshot:               snapshot,
		SnapshotObjectKey:      snapshotKey,
		SnapshotFilesObjectKey: snapshotFilesKey,
	}, nil
}

// ensureLiveUnixFS initializes liveFilesKey as a UnixFS FSNode object when absent.
func (r *BackupRunner) ensureLiveUnixFS(ctx context.Context, ws world.WorldState, liveFilesKey string, now time.Time) error {
	// Check whether the live UnixFS object already exists in the World.
	obj, found, err := ws.GetObject(ctx, liveFilesKey)
	world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	if found {
		return nil
	}

	// Create the empty FSNode root when absent.
	_, _, err = unixfs_world.FsInit(ctx, ws, "", liveFilesKey, unixfs_world.FSType_FSType_FS_NODE, nil, true, now)
	return errors.Wrapf(err, "initialize live unixfs object %q", liveFilesKey)
}

// capturePathInPlace syncs a directory via FolderLink (in-place FileSegmentStore)
// or captures a single top-level file or symlink into liveFilesKey.
func (r *BackupRunner) capturePathInPlace(
	ctx context.Context,
	ws world.WorldState,
	liveFilesKey string,
	relPath string,
	absPath string,
	flOpts folder.FolderLinkOptions,
	now time.Time,
) error {
	// Stat the target without following symlinks.
	info, err := os.Lstat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	dest := strings.Split(path.Clean(relPath), "/")

	// Directories sync in place through FolderLink with symlinks and xattrs.
	if info.IsDir() {
		fl, err := folder.NewFolderLinkWithOptions(r.eng, r.idx, liveFilesKey, absPath, dest, flOpts)
		if err != nil {
			return err
		}
		return fl.Sync(ctx, nil)
	}

	// Capture a single top-level symlink or regular dotfile under liveFilesKey.
	bgCtx := block.WithBackground(ctx)
	obj, found, err := ws.GetObject(bgCtx, liveFilesKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	if !found {
		return errors.Errorf("live unixfs object %q missing", liveFilesKey)
	}

	// Ensure parent directories exist when capturing a nested single file or link.
	for i := 1; i < len(dest); i++ {
		_, _, _ = unixfs_world.FsMknod(
			bgCtx, obj, "", unixfs_world.FSType_FSType_FS_NODE,
			[][]string{dest[:i]}, unixfs.NewFSCursorNodeType_Dir(), 0o755, now,
		)
	}

	// Remove any previous entry at dest before writing the updated file or link.
	_, _, _ = unixfs_world.FsRemove(bgCtx, obj, "", unixfs_world.FSType_FSType_FS_NODE, [][]string{dest}, now)
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(absPath)
		if err != nil {
			return err
		}
		isAbs := strings.HasPrefix(target, "/")
		trimmed := strings.TrimPrefix(filepath.ToSlash(target), "/")
		var tgtParts []string
		if trimmed != "" {
			tgtParts = strings.Split(trimmed, "/")
		}
		_, _, err = unixfs_world.FsSymlink(bgCtx, obj, "", unixfs_world.FSType_FSType_FS_NODE, dest, tgtParts, isAbs, now)
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}
	_, _, err = unixfs_world.FsMknodWithContent(
		bgCtx,
		ws,
		obj,
		"",
		unixfs_world.FSType_FSType_FS_NODE,
		dest,
		unixfs.NewFSCursorNodeType_File(),
		int64(len(data)),
		bytes.NewReader(data),
		info.Mode().Perm(),
		info.ModTime(),
	)
	return err
}

// sealSnapshot clones the live UnixFS root ref into snapshotFilesKey (O(1)
// zero-copy metadata pointer) and writes the immutable BackupSnapshot object
// in a single World write transaction.
func (r *BackupRunner) sealSnapshot(
	ctx context.Context,
	liveFilesKey string,
	snapshotFilesKey string,
	snapshotKey string,
	snapshot *s4wave_backup.BackupSnapshot,
) error {
	// Open one write transaction so the UnixFS pin and snapshot appear atomically.
	bgCtx := block.WithBackground(ctx)
	wtx, err := r.eng.NewTransaction(bgCtx, true)
	if err != nil {
		return errors.Wrap(err, "open snapshot write transaction")
	}
	defer wtx.Discard()

	// Clone the live UnixFS root ref into the snapshot's immutable UnixFS object.
	liveObj, found, err := wtx.GetObject(bgCtx, liveFilesKey)
	defer world.ReleaseObjectState(liveObj)
	if err != nil {
		return err
	}
	if !found {
		return errors.Errorf("live unixfs object %q not found", liveFilesKey)
	}
	rootRef, _, err := liveObj.GetRootRef(bgCtx)
	if err != nil {
		return err
	}
	rootRef = rootRef.CloneVT()

	// Pin the cloned UnixFS root ref under snapshotFilesKey and tag its type.
	snapFilesObj, err := wtx.CreateObject(bgCtx, snapshotFilesKey, rootRef)
	world.ReleaseObjectState(snapFilesObj)
	if err != nil {
		return errors.Wrapf(err, "pin immutable snapshot unixfs %q", snapshotFilesKey)
	}
	unixfsTypeID, _ := unixfs_world.FSTypeToTypeID(unixfs_world.FSType_FSType_FS_NODE)
	if err := world_types.SetObjectType(bgCtx, wtx, snapshotFilesKey, unixfsTypeID); err != nil {
		return err
	}

	// Write the immutable BackupSnapshot World object and commit.
	if err := s4wave_backup.CreateBackupSnapshot(bgCtx, wtx, snapshotKey, snapshot); err != nil {
		return err
	}
	return wtx.Commit(bgCtx)
}

// nextSnapshotID formats a strictly sortable unique snapshot ID combining Unix
// milliseconds, an in-process sequence counter, and a ULID.
func (r *BackupRunner) nextSnapshotID(now time.Time) string {
	// Pad the millisecond timestamp and sequence number for lexicographic order.
	ms := strconv.FormatInt(max(now.UnixMilli(), 0), 10)
	if len(ms) < 16 {
		ms = strings.Repeat("0", 16-len(ms)) + ms
	}
	seq := strconv.FormatUint(r.seq.Add(1), 10)
	if len(seq) < 6 {
		seq = strings.Repeat("0", 6-len(seq)) + seq
	}
	return ms + "-" + seq + "-" + ulid.NewULID()
}

// buildMachineProfile updates existing profile metadata with freshly classified rules.
func buildMachineProfile(
	existing *s4wave_backup.MachineProfile,
	machineID string,
	machineName string,
	absHome string,
	rules []*s4wave_backup.FolderRule,
	now time.Time,
) *s4wave_backup.MachineProfile {
	// Clone any existing profile so schedule and secret settings survive updates.
	out := existing.CloneVT()
	if out == nil {
		out = &s4wave_backup.MachineProfile{}
	}

	// Refresh host identity, classified rules, and timestamp.
	out.MachineId = machineID
	if strings.TrimSpace(machineName) != "" {
		out.MachineName = machineName
	}
	out.HomeDir = absHome
	out.Folders = rules
	out.UpdatedUnixMs = now.UnixMilli()
	return out
}

// defaultFolderLinkOptions returns the Mac backup in-place capture options.
func defaultFolderLinkOptions(override *folder.FolderLinkOptions) folder.FolderLinkOptions {
	if override != nil {
		out := *override
		out.TwoWay = false
		return out
	}
	return folder.FolderLinkOptions{
		IncludeSymlinks:    true,
		IncludeXattrs:      true,
		HonorBackupExclude: true,
		Background:         true,
	}
}

// collectNonPersonalForbiddenPaths returns all absolute paths that FolderLink
// must refuse recursively: Spacewave state roots, ExtraForbiddenRoots, and
// every FolderRule whose disposition is not PERSONAL_FILES or DOTFILES.
func collectNonPersonalForbiddenPaths(
	absHome string,
	forbidden []string,
	rules []*s4wave_backup.FolderRule,
	existing []string,
) []string {
	// Combine forbidden roots with non-personal rule paths so nested delegated
	// or excluded children can never be captured through FolderLink.
	out := make([]string, 0, len(forbidden)+len(existing)+len(rules))
	out = append(out, forbidden...)
	out = append(out, existing...)
	for _, rule := range rules {
		if rule == nil || isCapturedDisposition(rule.GetDisposition()) {
			continue
		}
		if rel := strings.TrimSpace(rule.GetPath()); rel != "" {
			out = append(out, filepath.Join(absHome, filepath.FromSlash(rel)))
		}
	}
	return folder.CanonicalizeRoots(out)
}
