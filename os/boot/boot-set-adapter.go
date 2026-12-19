package boot

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// bootSetMetaFile stores durable provenance (target image root ref and /boot-set
// tree SHA-256 digest) atomically inside a staged boot-set directory before it
// is renamed into place.
const bootSetMetaFile = ".spacewave-boot-set"

// Immutable content-addressed boot-set slot prefixes and durable selector
// filenames. Every staged boot set receives a fresh immutable bs-<16hex>
// directory so staging never mutates or deletes an active, standby, or
// untagged slot in place. Retired Spacewave slots are atomically renamed to
// trash-<16hex> before removal so a power cut mid-RemoveAll never bricks
// subsequent updates.
const (
	// bootSetSlotPrefix prefixes every immutable Spacewave boot-set slot dir.
	bootSetSlotPrefix = "bs-"
	// bootSetSlotHexLen is the number of lowercase hex characters after bs-.
	bootSetSlotHexLen = 16
	// bootSetStagePrefix prefixes temporary staging directories.
	bootSetStagePrefix = "stage-"
	// bootSetTrashPrefix prefixes retired Spacewave slots scheduled for removal.
	bootSetTrashPrefix = "trash-"
	// bootSetSelectorFile records the active boot slot for DirectoryBootSetAdapter.
	bootSetSelectorFile = "active-slot"
	// bootSetTrialSelectorFile records the staged trial slot for DirectoryBootSetAdapter.
	bootSetTrialSelectorFile = "trial-slot"
	// bootSetLegacyActiveDir names the pre-slot active directory preserved on
	// existing installations.
	bootSetLegacyActiveDir = "active"
	// bootSetLegacyTrialDir names the legacy trial directory from pre-slot releases.
	bootSetLegacyTrialDir = "trial"
	// BootSetSelectorEnv is the runtime switch enabling the immutable
	// bs-<16hex> FAT boot-set selector and Pi 4 tryboot path. It is OFF by
	// default to preserve prior rootfs-only production behavior; set
	// SPACEWAVE_OS_BOOT_SET_SELECTOR=1 (for example on the kernel command line)
	// to opt in.
	BootSetSelectorEnv = "SPACEWAVE_OS_BOOT_SET_SELECTOR"
)

// ErrBootSetAmbiguous reports that a staged boot-set directory or selector
// lacks durable evidence proving its state or uses an unsupported legacy trial
// format, so reconciliation preserved all existing data untouched instead of
// mutating, promoting, or deleting it.
var ErrBootSetAmbiguous = errors.New("boot-set: staged trial provenance is ambiguous or unsupported; preserving data")

// ErrUntriedBootSet reports that reliable kernel/firmware running-slot evidence
// is unavailable or does not match the staged trial boot set, so the trial
// boot set cannot be served or accepted.
var ErrUntriedBootSet = errors.New("boot-set: running kernel boot slot does not match staged trial; refusing untried boot set")

// ErrBootSetSelectorDisabled reports that a release changes /boot-set (kernel,
// DTB, firmware, or initramfs) while SPACEWAVE_OS_BOOT_SET_SELECTOR=1 is not
// enabled, so staging or acceptance failed closed without mutating FAT media.
var ErrBootSetSelectorDisabled = errors.New("boot-set: firmware selector updates are disabled by default; set SPACEWAVE_OS_BOOT_SET_SELECTOR=1 to opt in")

// ErrBootSetDirRequired reports that a release changes /boot-set while
// SPACEWAVE_OS_BOOT_SET_SELECTOR=1 is enabled, but no boot-set partition or
// directory is mounted to stage it.
var ErrBootSetDirRequired = errors.New("boot-set: changed /boot-set requires a mounted boot-set directory")

// BootSetSelectorEnabled reports whether the operator explicitly opted into
// immutable FAT boot-set selector updates via SPACEWAVE_OS_BOOT_SET_SELECTOR=1.
// Default is false so production devices retain prior rootfs-only behavior and
// never mount or rewrite FAT boot partitions without explicit opt-in.
func BootSetSelectorEnabled() bool {
	return strings.TrimSpace(os.Getenv(BootSetSelectorEnv)) == "1"
}

// BootSlotEvidence reports kernel- and firmware-attested evidence of which
// boot-set slot actually loaded the currently running kernel and initramfs.
//
// Reliable production sources (read-only kernel interfaces, never writable
// boot-partition files or userspace environment variables):
//  1. Raspberry Pi 4 GPU firmware Device Tree under /proc/device-tree/chosen:
//     - /proc/device-tree/chosen/os_prefix (NUL-terminated active os_prefix)
//     - /proc/device-tree/chosen/bootloader/tryboot (4-byte big-endian uint32;
//     must be non-zero when validating a one-shot tryboot transition)
//  2. Bootloader / QEMU kernel command line in /proc/cmdline:
//     - spacewave.boot_slot=<slotID> (must appear unambiguously with no
//     conflicting values)
//
// When neither reliable source is present, Available is false and trial
// boot-set verification fails closed with ErrUntriedBootSet.
type BootSlotEvidence struct {
	// Available reports whether a reliable kernel/firmware source identified
	// the running boot slot.
	Available bool
	// Slot is the running boot-set directory name reported by firmware/kernel.
	Slot string
	// TrybootVerified reports whether firmware explicitly confirmed a one-shot
	// tryboot (Pi 4 bootloader/tryboot != 0, or explicit bootloader slot arg).
	TrybootVerified bool
	// RequiresTryboot reports whether the evidence source is Pi 4 firmware,
	// where TrybootVerified must be true when trialSlot != activeSlot.
	RequiresTryboot bool
	// Source names the evidence provider ("pi4-devicetree", "proc-cmdline",
	// or "unavailable").
	Source string
}

// ReadRunningBootSlotEvidence reads reliable running boot-slot evidence from
// procRoot (normally "/proc"). It checks Pi 4 Device Tree chosen properties
// first and then /proc/cmdline spacewave.boot_slot=<slot>. If neither reliable
// source is available or values conflict, it returns Available=false so
// callers fail closed.
func ReadRunningBootSlotEvidence(procRoot string) BootSlotEvidence {
	// Prefer read-only Pi 4 GPU firmware Device Tree properties when present.
	chosenDir := filepath.Join(procRoot, "device-tree", "chosen")
	if rawPrefix, err := os.ReadFile(filepath.Join(chosenDir, "os_prefix")); err == nil { //nolint:gosec // read-only /proc/device-tree
		slot := strings.TrimRight(strings.TrimSpace(strings.TrimRight(string(rawPrefix), "\x00")), "/")
		trybootVerified := false
		if rawTry, terr := os.ReadFile(filepath.Join(chosenDir, "bootloader", "tryboot")); terr == nil && len(rawTry) == 4 { //nolint:gosec // read-only /proc/device-tree
			trybootVerified = binary.BigEndian.Uint32(rawTry) != 0
		}
		if slot != "" && isSafeSlotDirName(slot) {
			return BootSlotEvidence{
				Available:       true,
				Slot:            slot,
				TrybootVerified: trybootVerified,
				RequiresTryboot: true,
				Source:          "pi4-devicetree",
			}
		}
		return BootSlotEvidence{Available: false, Source: "pi4-devicetree-invalid"}
	}

	// Fall back to explicit bootloader-passed spacewave.boot_slot= in /proc/cmdline.
	if rawCmd, err := os.ReadFile(filepath.Join(procRoot, "cmdline")); err == nil { //nolint:gosec // read-only /proc/cmdline
		var slot string
		for field := range strings.FieldsSeq(string(rawCmd)) {
			val, ok := strings.CutPrefix(field, "spacewave.boot_slot=")
			if !ok {
				continue
			}
			val = strings.TrimRight(strings.TrimSpace(val), "/")
			if !isSafeSlotDirName(val) {
				return BootSlotEvidence{Available: false, Source: "proc-cmdline-invalid"}
			}
			if slot != "" && slot != val {
				return BootSlotEvidence{Available: false, Source: "proc-cmdline-conflict"}
			}
			slot = val
		}
		if slot != "" {
			return BootSlotEvidence{
				Available:       true,
				Slot:            slot,
				TrybootVerified: true,
				RequiresTryboot: false,
				Source:          "proc-cmdline",
			}
		}
	}
	return BootSlotEvidence{Available: false, Source: "unavailable"}
}

// BootSetAdapter stages, accepts, and rolls back a board's boot set (kernel,
// firmware, device tree, initramfs) for a target platform such as Pi FAT32,
// rEFInd, or a QEMU boot directory.
type BootSetAdapter interface {
	// StageBootSet stages the files in src into an immutable slot for the next
	// trial boot without modifying the currently accepted boot set.
	StageBootSet(ctx context.Context, src *unixfs.FSHandle) error
	// AcceptBootSet atomically switches the durable selector to the staged
	// trial slot after the trial revision reaches health.
	AcceptBootSet(ctx context.Context) error
	// RollbackBootSet clears the trial selector and retires a failed trial
	// boot set while keeping the accepted boot set intact.
	RollbackBootSet(ctx context.Context) error
}

// bootSetProvenance binds a staged boot-set directory to the exact image root
// and /boot-set content digest that produced it.
type bootSetProvenance struct {
	// Root is the canonical base58 BlockRef of the image revision that owns
	// this boot set.
	Root string
	// TreeSHA256 is the deterministic hashBootSetTree digest of the image's
	// /boot-set contents (excluding bootSetMetaFile).
	TreeSHA256 [32]byte
}

// provenanceBootSetAdapter is implemented by adapters that write durable
// provenance atomically inside the staging directory before publishing an
// immutable bs-<id> slot.
type provenanceBootSetAdapter interface {
	BootSetAdapter
	stageBootSetWithMeta(ctx context.Context, src *unixfs.FSHandle, slotID string, meta *bootSetProvenance) error
}

// slotBootSetAdapter is implemented by adapters that manage immutable boot-set
// slots via durable active and trial selectors.
type slotBootSetAdapter interface {
	provenanceBootSetAdapter
	activeSlotName() (string, error)
	trialSlotName() (string, error)
	writeTrialSelector(ctx context.Context, slotName string) error
	clearTrialSelector(ctx context.Context) error
}

// immutableBootSetSlotID returns the deterministic FAT32-safe immutable slot
// directory name ("bs-" + 16 lowercase hex chars) for (rootRef, treeSum).
func immutableBootSetSlotID(rootRef string, treeSum [32]byte) string {
	h := sha256.New()
	_, _ = io.WriteString(h, rootRef+"\x00")
	_, _ = h.Write(treeSum[:])
	return bootSetSlotPrefix + hex.EncodeToString(h.Sum(nil)[:bootSetSlotHexLen/2])
}

// isImmutableSlot reports whether name is a Spacewave-owned immutable slot
// directory name ("bs-" followed by 16 lowercase hex characters).
func isImmutableSlot(name string) bool {
	if !strings.HasPrefix(name, bootSetSlotPrefix) || len(name) != len(bootSetSlotPrefix)+bootSetSlotHexLen {
		return false
	}
	for i := len(bootSetSlotPrefix); i < len(name); i++ {
		c := name[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// isSafeSlotDirName reports whether name is a single safe directory name under
// a boot-set mount (no path separators, traversal, or scratch prefixes).
func isSafeSlotDirName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	if strings.HasPrefix(name, bootSetStagePrefix) || strings.HasPrefix(name, bootSetTrashPrefix) {
		return false
	}
	return true
}

// isValidTrialSlotName reports whether name is a supported immutable trial
// boot-set slot (bs-<16hex>). Legacy trial/, slot-a, and slot-b selectors are
// rejected before any mutation rather than migrated in place.
func isValidTrialSlotName(name string) bool {
	return isImmutableSlot(name)
}

// cleanScratchBootSetDirs removes Spacewave-owned stage-* and trash-* scratch
// directories left behind by interrupted writes or interrupted removals. It
// never touches active, trial, bs-*, or user directories.
func cleanScratchBootSetDirs(baseDir string) {
	// Scan top-level entries only and remove strictly stage-* and trash-* prefixes.
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	removed := false
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, bootSetStagePrefix) && !strings.HasPrefix(name, bootSetTrashPrefix) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(baseDir, name)); err == nil {
			removed = true
		}
	}
	if removed {
		_ = syncDir(baseDir)
	}
}

// retireSlotDir atomically renames a verified unused slot directory to a fresh
// trash-<hex> name before invoking os.RemoveAll so a power cut mid-removal
// leaves only an inert trash-* entry that never blocks future updates.
func retireSlotDir(baseDir, slotName string) error {
	// Guard against ever retiring empty or non-local names.
	if !isSafeSlotDirName(slotName) {
		return ErrBootSetAmbiguous
	}
	srcPath := filepath.Join(baseDir, slotName)
	if _, err := os.Lstat(srcPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	// Atomically move the directory under trash-* before deleting its contents.
	var randBuf [8]byte
	if _, err := rand.Read(randBuf[:]); err != nil {
		return err
	}
	trashPath := filepath.Join(baseDir, bootSetTrashPrefix+hex.EncodeToString(randBuf[:]))
	if err := os.Rename(srcPath, trashPath); err != nil {
		return err
	}
	if err := syncDir(baseDir); err != nil {
		return err
	}
	if err := os.RemoveAll(trashPath); err != nil {
		return err
	}
	return syncDir(baseDir)
}

// stageIntoImmutableSlot exports src (and optional durable provenance meta)
// into a synced stage-* directory and atomically publishes it at immutable
// filepath.Join(baseDir, slotID). If slotID already exists with intact matching
// contents it is reused in place with zero writes. It never deletes an active,
// standby, or untagged directory.
func stageIntoImmutableSlot(
	ctx context.Context,
	baseDir, slotID string,
	src *unixfs.FSHandle,
	meta *bootSetProvenance,
	activeSlot string,
) error {
	// Require a valid immutable slot name and clean prior scratch/trash dirs.
	if !isImmutableSlot(slotID) {
		return ErrBootSetAmbiguous
	}
	if err := os.MkdirAll(baseDir, 0o755); err != nil { //nolint:gosec // boot-set directory owned by init
		return err
	}
	cleanScratchBootSetDirs(baseDir)

	// Reuse an already-intact immutable slot in place; retire only a partial
	// non-active bs-* directory via trash-*.
	slotPath := filepath.Join(baseDir, slotID)
	if info, err := os.Lstat(slotPath); err == nil {
		if info.IsDir() && slotContentMatches(slotPath, meta) {
			return nil
		}
		if slotID == activeSlot {
			return ErrBootSetAmbiguous
		}
		if err := retireSlotDir(baseDir, slotID); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	// Write and sync the complete slot into a sibling stage-* directory first.
	tmp, err := os.MkdirTemp(baseDir, bootSetStagePrefix)
	if err != nil {
		return err
	}
	if err := exportDirSynced(ctx, tmp, src); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := writeBootSetProvenance(tmp, meta); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := syncDir(tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}

	// Publish the immutable slot with one atomic rename and sync baseDir.
	if err := os.Rename(tmp, slotPath); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return syncDir(baseDir)
}

// slotContentMatches reports whether slotPath holds an intact boot-set tree
// matching meta (both provenance and local tree SHA-256 when meta.Root != "",
// or local tree SHA-256 alone when meta.Root == "").
func slotContentMatches(slotPath string, meta *bootSetProvenance) bool {
	// Verify local tree digest and, when tracked, matching revision provenance.
	if meta == nil {
		return false
	}
	localSum, err := hashLocalBootSetTree(slotPath)
	if err != nil || localSum != meta.TreeSHA256 {
		return false
	}
	if meta.Root == "" {
		return true
	}
	stored, err := readBootSetProvenance(slotPath)
	return err == nil && stored.Root == meta.Root && stored.TreeSHA256 == meta.TreeSHA256
}

// pruneRetiredBootSets cleans Spacewave scratch/trash dirs and retires older
// proven Spacewave bs-* slots other than activeSlot, trialSlot, and
// keepBackupSlot. It NEVER touches non-bs-* directories (such as legacy active/,
// untagged slot-a/slot-b, or user directories) or any bs-* dir whose provenance
// is missing or corrupted.
func pruneRetiredBootSets(baseDir, activeSlot, trialSlot, keepBackupSlot string) {
	// Clean any interrupted stage-* or trash-* scratch directories first.
	cleanScratchBootSetDirs(baseDir)
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}

	// Retire only proven-intact third-generation bs-* slots via trash-*.
	for _, ent := range entries {
		name := ent.Name()
		if !isImmutableSlot(name) {
			continue
		}
		if name == activeSlot || name == trialSlot || name == keepBackupSlot {
			continue
		}
		slotPath := filepath.Join(baseDir, name)
		meta, err := readBootSetProvenance(slotPath)
		if err != nil {
			continue
		}
		localSum, err := hashLocalBootSetTree(slotPath)
		if err != nil || localSum != meta.TreeSHA256 {
			continue
		}
		_ = retireSlotDir(baseDir, name)
	}
}

// StageBootSetIfChanged compares /boot-set between acceptedRoot and trialRoot
// and invokes adapter.StageBootSet only when trialRoot carries a /boot-set
// whose contents differ from acceptedRoot's.
func StageBootSetIfChanged(
	ctx context.Context,
	acceptedRoot *unixfs.FSHandle,
	trialRoot *unixfs.FSHandle,
	adapter BootSetAdapter,
) (bool, error) {
	return StageBootSetIfChangedForRoot(ctx, acceptedRoot, trialRoot, "", adapter)
}

// StageBootSetIfChangedForRoot compares /boot-set between acceptedRoot and
// trialRoot and stages trialRoot's /boot-set into an immutable bs-<id> slot
// through adapter when it differs from acceptedRoot's. When trialRootRef is
// non-empty and adapter supports durable provenance, it records trialRootRef
// and the tree digest atomically inside the staged directory before rename.
func StageBootSetIfChangedForRoot(
	ctx context.Context,
	acceptedRoot *unixfs.FSHandle,
	trialRoot *unixfs.FSHandle,
	trialRootRef string,
	adapter BootSetAdapter,
) (bool, error) {
	// Require a trial root and adapter before inspecting boot sets.
	if trialRoot == nil {
		return false, errors.New("boot-set: trial root handle is required")
	}
	if adapter == nil {
		return false, errors.New("boot-set: adapter is required")
	}

	// Skip staging when the trial image carries no /boot-set directory.
	trialBoot, err := trialRoot.Lookup(ctx, BootSetDir)
	if errors.Is(err, unixfs_errors.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer trialBoot.Release()

	// Compute the trial boot-set digest once so it serves change detection,
	// immutable slot naming, and durable provenance tagging.
	trialSum, err := hashBootSetTree(ctx, trialBoot)
	if err != nil {
		return false, err
	}

	// Compare content digests when acceptedRoot also carries a /boot-set.
	if acceptedRoot != nil {
		accBoot, err := acceptedRoot.Lookup(ctx, BootSetDir)
		if err != nil && !errors.Is(err, unixfs_errors.ErrNotExist) {
			return false, err
		}
		if accBoot != nil {
			defer accBoot.Release()
			accSum, err := hashBootSetTree(ctx, accBoot)
			if err != nil {
				return false, err
			}
			if accSum == trialSum {
				return false, nil
			}
		}
	}

	// Stage the changed boot set into an immutable bs-<id> slot with provenance.
	if provAdapter, ok := adapter.(provenanceBootSetAdapter); ok {
		slotID := immutableBootSetSlotID(trialRootRef, trialSum)
		meta := &bootSetProvenance{Root: trialRootRef, TreeSHA256: trialSum}
		if err := provAdapter.stageBootSetWithMeta(ctx, trialBoot, slotID, meta); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := adapter.StageBootSet(ctx, trialBoot); err != nil {
		return false, err
	}
	return true, nil
}

// writeBootSetProvenance writes meta atomically and fsynced to bootSetMetaFile
// inside dir before dir is renamed into place. When meta is nil or meta.Root
// is empty (untagged direct StageBootSet calls), it writes nothing.
func writeBootSetProvenance(dir string, meta *bootSetProvenance) error {
	// Skip when no revision root provenance was supplied.
	if meta == nil || meta.Root == "" {
		return nil
	}
	payload := "root=" + meta.Root + "\nsha256=" + hex.EncodeToString(meta.TreeSHA256[:]) + "\n"
	return writeFileSynced(dir, bootSetMetaFile, []byte(payload))
}

// readBootSetProvenance reads and strictly validates bootSetMetaFile in dir.
// Missing or malformed metadata returns ErrBootSetAmbiguous so callers preserve
// unrecognized directories untouched.
func readBootSetProvenance(dir string) (*bootSetProvenance, error) {
	// Read the provenance file without following symlinks.
	metaPath := filepath.Join(dir, bootSetMetaFile)
	info, err := os.Lstat(metaPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrBootSetAmbiguous
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrBootSetAmbiguous
	}
	data, err := os.ReadFile(metaPath) //nolint:gosec // controlled boot-set provenance path
	if err != nil {
		return nil, err
	}

	// Parse exact key=value lines and reject any malformed or partial metadata.
	var root string
	var sumHex string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || v == "" {
			return nil, ErrBootSetAmbiguous
		}
		switch k {
		case "root":
			if root != "" {
				return nil, ErrBootSetAmbiguous
			}
			root = v
		case "sha256":
			if sumHex != "" {
				return nil, ErrBootSetAmbiguous
			}
			sumHex = v
		default:
			return nil, ErrBootSetAmbiguous
		}
	}

	// Validate both required fields and decode the SHA-256 digest.
	if root == "" || len(sumHex) != sha256.Size*2 {
		return nil, ErrBootSetAmbiguous
	}
	raw, err := hex.DecodeString(sumHex)
	if err != nil || len(raw) != sha256.Size {
		return nil, ErrBootSetAmbiguous
	}
	meta := &bootSetProvenance{Root: root}
	copy(meta.TreeSHA256[:], raw)
	return meta, nil
}

// hashBootSetTree computes a deterministic SHA-256 digest over all directory
// names and regular file contents under root.
func hashBootSetTree(ctx context.Context, root *unixfs.FSHandle) ([32]byte, error) {
	// Walk entries in sorted order so the digest is deterministic.
	h := sha256.New()
	if err := writeTreeHash(ctx, h, root, ""); err != nil {
		return [32]byte{}, err
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, nil
}

// hashLocalBootSetTree computes the exact same deterministic SHA-256 digest as
// hashBootSetTree over a local directory tree, ignoring only the top-level
// bootSetMetaFile. Symlinks or special files return ErrBootSetAmbiguous.
func hashLocalBootSetTree(rootDir string) ([32]byte, error) {
	// Walk entries in sorted order matching writeTreeHash byte-for-byte.
	h := sha256.New()
	if err := writeLocalTreeHash(h, rootDir, ""); err != nil {
		return [32]byte{}, err
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, nil
}

// writeLocalTreeHash recursively hashes sorted local directory entries and
// regular file contents, skipping only top-level bootSetMetaFile.
func writeLocalTreeHash(w io.Writer, dir, prefix string) error {
	// ReadDir returns entries sorted by filename.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		name := ent.Name()
		if prefix == "" && name == bootSetMetaFile {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		rel := prefix + "/" + name
		if _, err := io.WriteString(w, rel+"\x00"); err != nil {
			return err
		}
		mode := info.Mode()
		if mode.IsDir() {
			if err := writeLocalTreeHash(w, path, rel); err != nil {
				return err
			}
			continue
		}
		if mode.IsRegular() {
			f, err := os.Open(path) //nolint:gosec // controlled boot-set directory walk
			if err != nil {
				return err
			}
			_, err = io.Copy(w, f)
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			continue
		}
		return ErrBootSetAmbiguous
	}
	return nil
}

// writeTreeHash recursively hashes sorted directory entries and file contents.
func writeTreeHash(ctx context.Context, w io.Writer, dir *unixfs.FSHandle, prefix string) error {
	// Collect and sort directory entries.
	var names []string
	byName := make(map[string]unixfs.FSCursorDirent)
	if err := dir.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		names = append(names, ent.GetName())
		byName[ent.GetName()] = ent
		return nil
	}); err != nil {
		return err
	}
	sort.Strings(names)

	// Hash each subdirectory or regular file in sorted order.
	for _, name := range names {
		ent := byName[name]
		rel := prefix + "/" + name
		if _, err := io.WriteString(w, rel+"\x00"); err != nil {
			return err
		}
		if ent.GetIsDirectory() {
			child, err := dir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			err = writeTreeHash(ctx, w, child, rel)
			child.Release()
			if err != nil {
				return err
			}
			continue
		}
		if ent.GetIsFile() {
			f, err := unixfs_iofs.NewFS(ctx, dir).Open(name)
			if err != nil {
				return err
			}
			_, err = io.Copy(w, f)
			_ = f.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}
