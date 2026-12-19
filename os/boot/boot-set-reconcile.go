package boot

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
)

// BootSetMountPath is the default mountpoint for a board's FAT32 boot partition.
const BootSetMountPath = "/boot-set"

// BootSetMountDir returns BootSetMountPath when SPACEWAVE_OS_BOOT_SET_SELECTOR=1
// is enabled and /boot-set holds a mounted Pi 4 boot partition, or "" otherwise.
func BootSetMountDir() string {
	if !BootSetSelectorEnabled() {
		return ""
	}
	if IsPi4BootPartition(BootSetMountPath) {
		return BootSetMountPath
	}
	return ""
}

// ShouldTrybootReboot reports whether SPACEWAVE_OS_BOOT_SET_SELECTOR=1 is
// enabled and the mounted Pi 4 boot partition currently carries a tryboot.txt
// selector for a staged trial reboot. Callers MUST invoke this BEFORE
// unmounting /boot-set.
func ShouldTrybootReboot() bool {
	return ShouldTrybootRebootDir(BootSetMountDir())
}

// ShouldTrybootRebootDir reports whether SPACEWAVE_OS_BOOT_SET_SELECTOR=1 is
// enabled and dir is a Pi 4 boot partition carrying a tryboot.txt selector file.
func ShouldTrybootRebootDir(dir string) bool {
	if !BootSetSelectorEnabled() || !IsPi4BootPartition(dir) {
		return false
	}
	info, err := os.Lstat(filepath.Join(dir, pi4TrybootFile))
	return err == nil && info.Mode().IsRegular()
}

// selectSlotBootSetAdapter chooses Pi4BootSetAdapter when bootSetDir holds a
// Raspberry Pi 4 FAT32 boot partition and DirectoryBootSetAdapter otherwise.
func selectSlotBootSetAdapter(bootSetDir string) (slotBootSetAdapter, error) {
	if IsPi4BootPartition(bootSetDir) {
		return NewPi4BootSetAdapter(bootSetDir)
	}
	return NewDirectoryBootSetAdapter(bootSetDir)
}

// VerifyTrialBootSlot checks reliable kernel/firmware running-slot evidence
// against a staged immutable trial boot-set slot. It fails closed with
// ErrUntriedBootSet when evidence is unavailable, when ev.Slot does not match
// trialSlot, or on Pi 4 when firmware did not confirm tryboot != 0 for a
// trialSlot != activeSlot transition.
func VerifyTrialBootSlot(bootSetDir, activeSlot, trialSlot string, ev BootSlotEvidence) error {
	// Require reliable evidence and an exact immutable trialSlot match.
	if !ev.Available {
		return ErrUntriedBootSet
	}
	if !isImmutableSlot(trialSlot) || ev.Slot != trialSlot {
		return ErrUntriedBootSet
	}
	if IsPi4BootPartition(bootSetDir) && activeSlot != trialSlot && ev.RequiresTryboot && !ev.TrybootVerified {
		return ErrUntriedBootSet
	}
	return nil
}

// verifyRunningTrialBootSet checks during trial boot selection whether any
// staged trial boot set in bootSetDir matches reliable running-slot evidence.
// Rootfs-only trials (no trial selector and no legacy trial/) pass directly.
// Any staged trial boot set whose running slot does not match (or whose
// evidence is unavailable, or which uses an unsupported legacy trial format)
// fails closed so an untried kernel/DTB/firmware is never served or accepted.
func verifyRunningTrialBootSet(bootSetDir string, ev BootSlotEvidence) error {
	// Rootfs-only trials with no bootSetDir or no staged trial files pass directly.
	if bootSetDir == "" {
		return nil
	}
	_, legacyErr := os.Lstat(filepath.Join(bootSetDir, bootSetLegacyTrialDir))
	_, tryErr := os.Lstat(filepath.Join(bootSetDir, pi4TrybootFile))
	_, dirTrialErr := os.Lstat(filepath.Join(bootSetDir, bootSetTrialSelectorFile))
	if allNotExist(legacyErr, tryErr, dirTrialErr) {
		return nil
	}
	if legacyErr == nil {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=unsupported-legacy-trial")
		return ErrBootSetAmbiguous
	}

	// Read active and trial selectors (rejecting legacy non-bs-* selectors).
	adapter, err := selectSlotBootSetAdapter(bootSetDir)
	if err != nil {
		return err
	}
	activeSlot, err := adapter.activeSlotName()
	if err != nil {
		return err
	}
	trialSlot, err := adapter.trialSlotName()
	if err != nil {
		return err
	}
	if trialSlot == "" {
		return ErrBootSetAmbiguous
	}

	// Verify that the currently running kernel/initramfs came from trialSlot.
	if err := VerifyTrialBootSlot(bootSetDir, activeSlot, trialSlot, ev); err != nil {
		println("SPACEWAVE_OS_TRIAL_BOOT_SLOT_MISMATCH want=" + trialSlot + " got=" + ev.Slot + " source=" + ev.Source)
		return err
	}
	return nil
}

// prepareAcceptedBootSet validates bootSetDir and reliable running-slot
// evidence against candidate BEFORE AcceptTrial commits accepted in
// image.s4wave. It performs ZERO mutations on bootSetDir: any unsupported
// legacy trial/, non-bs-* trial selector, corrupted/mismatched provenance, or
// untried/unavailable running-slot evidence is rejected BEFORE AcceptTrial
// moves accepted, preserving all existing data untouched.
func prepareAcceptedBootSet(
	ctx context.Context,
	le *logrus.Entry,
	systemDir, bootSetDir string,
	candidate *bucket.ObjectRef,
	bootSetChanged bool,
	ev BootSlotEvidence,
) error {
	// Skip when no boot-set directory is configured; require opt-in otherwise.
	if bootSetDir == "" {
		return nil
	}
	if !BootSetSelectorEnabled() {
		return ErrBootSetSelectorDisabled
	}

	// Refuse an unstaged changed /boot-set; allow rootfs-only trials with no selector.
	_, legacyErr := os.Lstat(filepath.Join(bootSetDir, bootSetLegacyTrialDir))
	_, tryErr := os.Lstat(filepath.Join(bootSetDir, pi4TrybootFile))
	_, dirTrialErr := os.Lstat(filepath.Join(bootSetDir, bootSetTrialSelectorFile))
	if allNotExist(legacyErr, tryErr, dirTrialErr) {
		if bootSetChanged {
			println("SPACEWAVE_OS_TRIAL_BOOT_SLOT_MISMATCH want=staged-trial got=none source=" + ev.Source)
			return ErrUntriedBootSet
		}
		return nil
	}

	// Reject any legacy trial/ directory before any mutation, preserving it untouched.
	if legacyErr == nil {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=unsupported-legacy-trial")
		return ErrBootSetAmbiguous
	}
	if !errors.Is(legacyErr, os.ErrNotExist) {
		return legacyErr
	}

	// Select the adapter and verify active and immutable bs-* trial selectors.
	adapter, err := selectSlotBootSetAdapter(bootSetDir)
	if err != nil {
		return err
	}
	activeSlot, err := adapter.activeSlotName()
	if err != nil {
		return err
	}
	trialSlot, err := adapter.trialSlotName()
	if err != nil {
		return err
	}
	if !isImmutableSlot(trialSlot) {
		return ErrBootSetAmbiguous
	}

	// Never accept an untried boot set: require reliable running-slot match.
	if err := VerifyTrialBootSlot(bootSetDir, activeSlot, trialSlot, ev); err != nil {
		println("SPACEWAVE_OS_TRIAL_BOOT_SLOT_MISMATCH want=" + trialSlot + " got=" + ev.Slot + " source=" + ev.Source)
		return err
	}

	// Read candidate's /boot-set digest from image.s4wave.
	if candidate.GetRootRef().GetEmpty() {
		return ErrBootSetAmbiguous
	}
	candidateRoot := candidate.GetRootRef().MarshalString()
	hasBootSet, candidateSum, err := readImageBootSetDigest(ctx, le, systemDir, candidate)
	if err != nil {
		return err
	}

	// Verify trialSlot exists as a directory whose tree hash matches the candidate image.
	trialPath := filepath.Join(bootSetDir, trialSlot)
	trialInfo, err := os.Lstat(trialPath)
	if err != nil || !trialInfo.IsDir() {
		return ErrBootSetAmbiguous
	}
	localSum, err := hashLocalBootSetTree(trialPath)
	if err != nil {
		return err
	}
	if !hasBootSet || localSum != candidateSum {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=pre-accept-digest-mismatch")
		return ErrBootSetAmbiguous
	}

	// Verify trialSlot provenance binds directly to the candidate root and digest.
	meta, err := readBootSetProvenance(trialPath)
	if err != nil || meta.Root != candidateRoot || meta.TreeSHA256 != candidateSum {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=pre-accept-provenance-mismatch")
		return ErrBootSetAmbiguous
	}
	return nil
}

// reconcileAcceptedBootSet reconciles any pending immutable bs-<16hex> trial
// selector (tryboot.txt on Pi 4 or trial-slot on Directory) under bootSetDir
// against the durable accepted image stored in systemDir. It returns
// promoted=true when it flipped the active selector from an older slot to
// accepted's slot so PID 1 reboots into the newly promoted kernel/initramfs
// before serving.
//
// Unsupported legacy trial/ directories and non-bs-* trial selectors are
// rejected with ErrBootSetAmbiguous WITHOUT modifying or deleting any legacy
// data. When no trial selector and no legacy trial/ directory exist,
// reconcileAcceptedBootSet cleans only Spacewave stage-*/trash-* scratch dirs,
// performs zero selector writes, and does not open image.s4wave.
func reconcileAcceptedBootSet(
	ctx context.Context,
	le *logrus.Entry,
	systemDir, bootSetDir string,
	accepted *bucket.ObjectRef,
) (bool, error) {
	// Skip when no boot-set directory is configured; require opt-in before touching FAT.
	if bootSetDir == "" {
		return false, nil
	}
	if !BootSetSelectorEnabled() {
		return false, ErrBootSetSelectorDisabled
	}
	cleanScratchBootSetDirs(bootSetDir)

	// Reject any legacy trial/ directory untouched before mutating selectors.
	if _, legacyErr := os.Lstat(filepath.Join(bootSetDir, bootSetLegacyTrialDir)); legacyErr == nil {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=unsupported-legacy-trial")
		return false, ErrBootSetAmbiguous
	} else if !errors.Is(legacyErr, os.ErrNotExist) {
		return false, legacyErr
	}

	// Fast path: exit with zero writes when no trial selector exists.
	_, tryErr := os.Lstat(filepath.Join(bootSetDir, pi4TrybootFile))
	_, dirTrialErr := os.Lstat(filepath.Join(bootSetDir, bootSetTrialSelectorFile))
	if allNotExist(tryErr, dirTrialErr) {
		return false, nil
	}
	if tryErr != nil && !errors.Is(tryErr, os.ErrNotExist) {
		return false, tryErr
	}
	if dirTrialErr != nil && !errors.Is(dirTrialErr, os.ErrNotExist) {
		return false, dirTrialErr
	}

	// Select the matching slot adapter and read both durable selectors.
	adapter, err := selectSlotBootSetAdapter(bootSetDir)
	if err != nil {
		return false, err
	}
	activeSlot, err := adapter.activeSlotName()
	if err != nil {
		if errors.Is(err, ErrBootSetAmbiguous) {
			println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=invalid-active-selector")
		}
		return false, err
	}
	trialSlot, err := adapter.trialSlotName()
	if err != nil {
		if errors.Is(err, ErrBootSetAmbiguous) {
			println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=invalid-or-legacy-trial-selector")
		}
		return false, err
	}
	if !isImmutableSlot(trialSlot) {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=mismatched-selector-layout")
		return false, ErrBootSetAmbiguous
	}

	// Read the durable accepted image's /boot-set digest from image.s4wave.
	if accepted.GetRootRef().GetEmpty() {
		return false, ErrBootSetAmbiguous
	}
	acceptedRoot := accepted.GetRootRef().MarshalString()
	hasBootSet, acceptedSum, err := readImageBootSetDigest(ctx, le, systemDir, accepted)
	if err != nil {
		return false, err
	}

	// Verify the referenced immutable trial slot exists on disk.
	trialPath := filepath.Join(bootSetDir, trialSlot)
	trialInfo, err := os.Lstat(trialPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=trial-slot-missing")
			return false, ErrBootSetAmbiguous
		}
		return false, err
	}
	if !trialInfo.IsDir() {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=trial-slot-not-dir")
		return false, ErrBootSetAmbiguous
	}

	// Require intact durable provenance and matching on-disk tree hash.
	meta, err := readBootSetProvenance(trialPath)
	if err != nil {
		if errors.Is(err, ErrBootSetAmbiguous) {
			println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=missing-or-invalid-provenance")
		}
		return false, err
	}
	localSum, err := hashLocalBootSetTree(trialPath)
	if err != nil {
		if errors.Is(err, ErrBootSetAmbiguous) {
			println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=unverifiable-trial-tree")
		}
		return false, err
	}
	if localSum != meta.TreeSHA256 {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=trial-digest-mismatch")
		return false, ErrBootSetAmbiguous
	}

	// Promote when provenance and digest match accepted: clear redundant trial
	// selector if already active, else flip active selector and signal reboot.
	if meta.Root == acceptedRoot {
		if !hasBootSet || acceptedSum != meta.TreeSHA256 {
			println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=accepted-digest-mismatch")
			return false, ErrBootSetAmbiguous
		}
		if activeSlot == trialSlot {
			if err := adapter.clearTrialSelector(ctx); err != nil {
				println("SPACEWAVE_OS_BOOT_SET_ACCEPT_ERR err=" + err.Error())
				return false, err
			}
			println("SPACEWAVE_OS_BOOT_SET_ACCEPTED dir=" + bootSetDir + " slot=" + trialSlot)
			return false, nil
		}
		if err := adapter.AcceptBootSet(ctx); err != nil {
			println("SPACEWAVE_OS_BOOT_SET_ACCEPT_ERR err=" + err.Error())
			return false, err
		}
		println("SPACEWAVE_OS_BOOT_SET_ACCEPTED dir=" + bootSetDir + " slot=" + trialSlot)
		return true, nil
	}

	// Discard only when proven to belong to a different revision root and NOT
	// currently selected as active.
	if activeSlot == trialSlot {
		println("SPACEWAVE_OS_BOOT_SET_AMBIGUOUS dir=" + bootSetDir + " reason=active-slot-root-mismatch")
		return false, ErrBootSetAmbiguous
	}
	if err := adapter.RollbackBootSet(ctx); err != nil {
		println("SPACEWAVE_OS_BOOT_SET_ROLLBACK_ERR err=" + err.Error())
		return false, err
	}
	println("SPACEWAVE_OS_BOOT_SET_ROLLED_BACK dir=" + bootSetDir + " slot=" + trialSlot)
	return false, nil
}

// bootSetChangedInStore opens systemDir/image.s4wave read-only and reports
// whether trial carries a /boot-set directory whose contents differ from
// accepted's /boot-set. It never mounts or writes any FAT boot-set directory.
func bootSetChangedInStore(
	ctx context.Context,
	le *logrus.Entry,
	systemDir string,
	accepted, trial *bucket.ObjectRef,
) (bool, error) {
	// Inspect trial's /boot-set first; absence means no boot-set update is needed.
	trialHas, trialSum, err := readImageBootSetDigest(ctx, le, systemDir, trial)
	if err != nil {
		return false, err
	}
	if !trialHas {
		return false, nil
	}
	if accepted == nil || accepted.GetRootRef().GetEmpty() {
		return true, nil
	}

	// Compare trial's /boot-set digest against accepted's /boot-set digest.
	accHas, accSum, err := readImageBootSetDigest(ctx, le, systemDir, accepted)
	if err != nil {
		return false, err
	}
	if !accHas {
		return true, nil
	}
	return accSum != trialSum, nil
}

// readImageBootSetDigest opens systemDir/image.s4wave read-only and returns
// whether image carries a /boot-set directory and its deterministic SHA-256
// digest.
func readImageBootSetDigest(
	ctx context.Context,
	le *logrus.Entry,
	systemDir string,
	image *bucket.ObjectRef,
) (bool, [32]byte, error) {
	// Open image.s4wave read-only to inspect the accepted revision's /boot-set.
	vol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{
		Path:          filepath.Join(systemDir, "image.s4wave"),
		NoGenerateKey: true,
		ReadOnly:      true,
	})
	if err != nil {
		return false, [32]byte{}, err
	}
	defer vol.Close() //nolint:errcheck

	// Mount a read-only UnixFS handle for image and look up /boot-set.
	cs, err := imageCursor(ctx, le, vol, image)
	if err != nil {
		return false, [32]byte{}, err
	}
	fs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cs, nil)
	root, err := unixfs.NewFSHandle(fs)
	if err != nil {
		fs.Release()
		return false, [32]byte{}, err
	}
	defer root.Release()

	// Look up /boot-set inside the image; absence is valid and distinct from errors.
	bootDir, err := root.Lookup(ctx, BootSetDir)
	if errors.Is(err, unixfs_errors.ErrNotExist) {
		return false, [32]byte{}, nil
	}
	if err != nil {
		return false, [32]byte{}, err
	}
	defer bootDir.Release()

	// Hash the image's /boot-set tree deterministically.
	sum, err := hashBootSetTree(ctx, bootDir)
	if err != nil {
		return false, [32]byte{}, err
	}
	return true, sum, nil
}

// readAuthorizedImageRef reads the full bucket.ObjectRef (including inline
// transform configuration) stored inside the authorization block auth in
// systemDir/image.s4wave, checking that its root equals wantRoot.
func readAuthorizedImageRef(
	ctx context.Context,
	systemDir string,
	auth, wantRoot *block.BlockRef,
) (_ *bucket.ObjectRef, retErr error) {
	// Open image.s4wave read-only and read the authorization block.
	db, err := s4db.Open(filepath.Join(systemDir, "image.s4wave"), s4db.Options{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, db.Close()) }()

	// Decode the authorized image ObjectRef and confirm its root matches wantRoot.
	signed, err := readAuthorization(ctx, store_kvtx.NewKVTx(store_kvkey.NewDefaultKVKey(), db, nil), auth)
	if err != nil {
		return nil, err
	}
	image := &bucket.ObjectRef{}
	if err := image.UnmarshalVT(signed.GetData()); err != nil {
		return nil, err
	}
	if wantRoot != nil && !image.GetRootRef().EqualsRef(wantRoot) {
		return nil, errors.New("accept: authorization block does not match accepted root")
	}
	return image, nil
}

// allNotExist reports whether every error in errs is os.ErrNotExist.
func allNotExist(errs ...error) bool {
	// Return false as soon as any error is nil or a non-ErrNotExist fault.
	for _, err := range errs {
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}
