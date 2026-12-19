package boot

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// DirectoryBootSetAdapter stages, accepts, and rolls back a board's boot set
// inside a local directory layout using immutable content-addressed slot
// directories (<dir>/bs-<16hex>) and atomic durable selector files
// (<dir>/active-slot and <dir>/trial-slot). The active slot directory is never
// renamed, mutated, or deleted while selected, and staging never deletes an
// existing standby or untagged directory in place.
type DirectoryBootSetAdapter struct {
	// baseDir holds immutable bs-* slots, active-slot, and trial-slot.
	baseDir string
}

// NewDirectoryBootSetAdapter constructs a DirectoryBootSetAdapter rooted at
// baseDir.
func NewDirectoryBootSetAdapter(baseDir string) (*DirectoryBootSetAdapter, error) {
	if baseDir == "" {
		return nil, errors.New("boot-set: base directory is required")
	}
	return &DirectoryBootSetAdapter{baseDir: baseDir}, nil
}

// ActiveSlot returns the durable active slot directory name (bs-<id>, legacy
// active, slot-a/slot-b, or "" when uninitialized).
func (a *DirectoryBootSetAdapter) ActiveSlot() (string, error) {
	return a.activeSlotName()
}

// TrialSlot returns the currently staged trial slot directory name, or "" when
// no trial selector exists.
func (a *DirectoryBootSetAdapter) TrialSlot() (string, error) {
	return a.trialSlotName()
}

// activeSlotName reads active-slot, falling back to legacy active/ when no
// selector file exists yet and returning ErrBootSetAmbiguous on corrupt input.
func (a *DirectoryBootSetAdapter) activeSlotName() (string, error) {
	// Check active-slot without following symlinks.
	selPath := filepath.Join(a.baseDir, bootSetSelectorFile)
	info, err := os.Lstat(selPath)
	if errors.Is(err, os.ErrNotExist) {
		if legacyInfo, lerr := os.Lstat(filepath.Join(a.baseDir, bootSetLegacyActiveDir)); lerr == nil && legacyInfo.IsDir() {
			return bootSetLegacyActiveDir, nil
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrBootSetAmbiguous
	}

	// Parse and validate the recorded slot name.
	data, err := os.ReadFile(selPath) //nolint:gosec // controlled boot-set selector path
	if err != nil {
		return "", err
	}
	slot := strings.TrimSpace(string(data))
	if !isSafeSlotDirName(slot) {
		return "", ErrBootSetAmbiguous
	}
	return slot, nil
}

// trialSlotName reads trial-slot, returning "" when absent and
// ErrBootSetAmbiguous when malformed or non-regular.
func (a *DirectoryBootSetAdapter) trialSlotName() (string, error) {
	// Check trial-slot without following symlinks.
	selPath := filepath.Join(a.baseDir, bootSetTrialSelectorFile)
	info, err := os.Lstat(selPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrBootSetAmbiguous
	}

	// Parse and validate the recorded trial slot name.
	data, err := os.ReadFile(selPath) //nolint:gosec // controlled boot-set selector path
	if err != nil {
		return "", err
	}
	slot := strings.TrimSpace(string(data))
	if !isValidTrialSlotName(slot) {
		return "", ErrBootSetAmbiguous
	}
	return slot, nil
}

// StageBootSet hashes src, publishes it into a fresh immutable bs-<id> slot,
// and writes trial-slot without modifying active-slot or any existing slot.
func (a *DirectoryBootSetAdapter) StageBootSet(ctx context.Context, src *unixfs.FSHandle) error {
	// Derive the immutable slot ID from src's content digest.
	sum, err := hashBootSetTree(ctx, src)
	if err != nil {
		return err
	}
	slotID := immutableBootSetSlotID("", sum)
	return a.stageBootSetWithMeta(ctx, src, slotID, &bootSetProvenance{TreeSHA256: sum})
}

// stageBootSetWithMeta publishes src (and optional durable provenance) into
// immutable slotID and then atomically replaces trial-slot via writeFileSynced
// without pre-deleting any existing trial selector.
func (a *DirectoryBootSetAdapter) stageBootSetWithMeta(ctx context.Context, src *unixfs.FSHandle, slotID string, meta *bootSetProvenance) error {
	// Reject ambiguous or unsupported selectors before mutating disk, then stage immutable slotID first.
	activeSlot, err := a.activeSlotName()
	if err != nil {
		return err
	}
	if _, err := a.trialSlotName(); err != nil {
		return err
	}
	if err := stageIntoImmutableSlot(ctx, a.baseDir, slotID, src, meta, activeSlot); err != nil {
		return err
	}
	return a.writeTrialSelector(ctx, slotID)
}

// writeTrialSelector atomically writes trial-slot pointing at slotName.
func (a *DirectoryBootSetAdapter) writeTrialSelector(_ context.Context, slotName string) error {
	if !isImmutableSlot(slotName) {
		return ErrBootSetAmbiguous
	}
	if err := writeFileSynced(a.baseDir, bootSetTrialSelectorFile, []byte(slotName+"\n")); err != nil {
		return err
	}
	return syncDir(a.baseDir)
}

// AcceptBootSet atomically flips active-slot to the complete immutable trial
// slot, clears trial-slot, and retires older third-generation Spacewave slots
// while preserving the immediate previous active slot intact on disk.
func (a *DirectoryBootSetAdapter) AcceptBootSet(ctx context.Context) error {
	// Require a valid trial selector pointing at a complete immutable slot dir.
	prevActive, err := a.activeSlotName()
	if err != nil {
		return err
	}
	trialSlot, err := a.trialSlotName()
	if err != nil {
		return err
	}
	if !isImmutableSlot(trialSlot) {
		return errors.New("boot-set: immutable trial selector missing")
	}
	trialInfo, err := os.Lstat(filepath.Join(a.baseDir, trialSlot))
	if err != nil || !trialInfo.IsDir() {
		return errors.Join(errors.New("boot-set: trial slot directory missing"), err)
	}

	// Atomically flip active-slot first, then remove the redundant trial-slot.
	if err := writeFileSynced(a.baseDir, bootSetSelectorFile, []byte(trialSlot+"\n")); err != nil {
		return err
	}
	if err := syncDir(a.baseDir); err != nil {
		return err
	}
	if err := a.clearTrialSelector(ctx); err != nil {
		return err
	}

	// Retain trialSlot (now active) and prevActive (backup); retire older bs-*.
	pruneRetiredBootSets(a.baseDir, trialSlot, "", prevActive)
	return nil
}

// clearTrialSelector removes trial-slot and syncs baseDir.
func (a *DirectoryBootSetAdapter) clearTrialSelector(_ context.Context) error {
	// Remove trial-slot if present and flush directory entries.
	err := os.Remove(filepath.Join(a.baseDir, bootSetTrialSelectorFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(a.baseDir)
}

// RollbackBootSet removes trial-slot first and then retires a failed immutable
// bs-* slot via trash-* while leaving active-slot and its active slot intact.
func (a *DirectoryBootSetAdapter) RollbackBootSet(ctx context.Context) error {
	// Read both selectors and refuse to ever remove the currently active slot.
	activeSlot, err := a.activeSlotName()
	if err != nil {
		return err
	}
	trialSlot, err := a.trialSlotName()
	if err != nil {
		return err
	}
	if trialSlot == "" {
		return nil
	}
	if trialSlot == activeSlot {
		return ErrBootSetAmbiguous
	}

	// Clear trial-slot before retiring the failed immutable slot via trash-*.
	if err := a.clearTrialSelector(ctx); err != nil {
		return err
	}
	if isImmutableSlot(trialSlot) {
		return retireSlotDir(a.baseDir, trialSlot)
	}
	return nil
}

// exportDirSynced recursively writes directories and regular files from src
// into dstDir, syncing every file and directory to disk.
func exportDirSynced(ctx context.Context, dstDir string, src *unixfs.FSHandle) error {
	// Enumerate src entries before recursing.
	var entries []unixfs.FSCursorDirent
	if err := src.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		entries = append(entries, ent)
		return nil
	}); err != nil {
		return err
	}
	for _, ent := range entries {
		name := ent.GetName()
		dstPath := filepath.Join(dstDir, name)
		if ent.GetIsDirectory() {
			if err := os.MkdirAll(dstPath, 0o755); err != nil { //nolint:gosec // boot-set subdir
				return err
			}
			child, err := src.Lookup(ctx, name)
			if err != nil {
				return err
			}
			err = exportDirSynced(ctx, dstPath, child)
			child.Release()
			if err != nil {
				return err
			}
			continue
		}
		if ent.GetIsFile() {
			if err := copyFileSynced(ctx, dstPath, src, name); err != nil {
				return err
			}
		}
	}
	return syncDir(dstDir)
}

// copyFileSynced streams one file from src into dstPath and calls Sync.
func copyFileSynced(ctx context.Context, dstPath string, src *unixfs.FSHandle, name string) error {
	// Stream file content from UnixFS to disk and flush before closing.
	in, err := unixfs_iofs.NewFS(ctx, src).Open(name)
	if err != nil {
		return err
	}
	defer in.Close()                                                            //nolint:errcheck
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644) //nolint:gosec // boot-set file
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// syncDir opens dir and calls Sync so directory entry updates are durable.
func syncDir(dir string) error {
	// Open the directory descriptor and flush its entries to disk.
	d, err := os.Open(dir) //nolint:gosec // local directory managed by boot adapter
	if err != nil {
		return err
	}
	err = d.Sync()
	_ = d.Close()
	return err
}

// _ are type assertions.
var (
	_ BootSetAdapter           = (*DirectoryBootSetAdapter)(nil)
	_ provenanceBootSetAdapter = (*DirectoryBootSetAdapter)(nil)
	_ slotBootSetAdapter       = (*DirectoryBootSetAdapter)(nil)
)
