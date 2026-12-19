package boot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/s4wave/spacewave/db/unixfs"
)

// pi4ConfigFile names the Raspberry Pi 4 FAT32 boot configuration file.
const pi4ConfigFile = "config.txt"

// pi4TrybootFile names the Raspberry Pi 4 one-shot trial boot configuration file.
const pi4TrybootFile = "tryboot.txt"

// pi4FirmwareMarker names the Raspberry Pi 4 GPU firmware binary on a FAT32 boot partition.
const pi4FirmwareMarker = "start4.elf"

// Pi4BootSetAdapter stages, accepts, and rolls back a Raspberry Pi 4 FAT32 boot
// partition using immutable content-addressed slot directories
// (<bootMount>/bs-<16hex>) and the Pi 4 firmware's native config.txt /
// tryboot.txt os_prefix selector (always emitted under [all] when conditional
// sections are present). The directory referenced by config.txt is never
// renamed, mutated, or removed while selected, and staging never deletes an
// existing standby or untagged slot in place.
type Pi4BootSetAdapter struct {
	// bootMount is the mounted FAT32 boot partition path (for example /boot-set).
	bootMount string
}

// NewPi4BootSetAdapter constructs a Pi4BootSetAdapter rooted at bootMount.
func NewPi4BootSetAdapter(bootMount string) (*Pi4BootSetAdapter, error) {
	if bootMount == "" {
		return nil, errors.New("pi4-boot-set: boot partition mount path is required")
	}
	return &Pi4BootSetAdapter{bootMount: bootMount}, nil
}

// IsPi4BootPartition reports whether bootMount looks like a Raspberry Pi 4
// FAT32 boot partition by checking for config.txt or start4.elf.
func IsPi4BootPartition(bootMount string) bool {
	if bootMount == "" {
		return false
	}
	for _, marker := range []string{pi4ConfigFile, pi4FirmwareMarker} {
		if _, err := os.Stat(filepath.Join(bootMount, marker)); err == nil {
			return true
		}
	}
	return false
}

// ActiveSlot returns the durable slot directory currently selected by
// config.txt's Pi 4-applicable os_prefix (bs-<id>, legacy active, slot-a/slot-b,
// or "" when unset).
func (a *Pi4BootSetAdapter) ActiveSlot() (string, error) {
	return a.activeSlotName()
}

// TrialSlot returns the trial slot directory currently selected by
// tryboot.txt's Pi 4-applicable os_prefix, or "" when tryboot.txt is absent.
func (a *Pi4BootSetAdapter) TrialSlot() (string, error) {
	return a.trialSlotName()
}

// activeSlotName parses config.txt's Pi 4-applicable os_prefix to identify the
// active slot directory. An absent os_prefix falls back to legacy active/ if
// present; an explicit empty os_prefix= selects the FAT32 root ("", nil).
func (a *Pi4BootSetAdapter) activeSlotName() (string, error) {
	// Read config.txt if present and extract its Pi 4-applicable os_prefix.
	cfgPath := filepath.Join(a.bootMount, pi4ConfigFile)
	cfg, err := readOptionalFile(cfgPath)
	if err != nil {
		return "", err
	}
	prefix, found := parsePi4OSPrefix(cfg)
	if !found {
		if legacyInfo, lerr := os.Lstat(filepath.Join(a.bootMount, bootSetLegacyActiveDir)); lerr == nil && legacyInfo.IsDir() {
			return bootSetLegacyActiveDir, nil
		}
		return "", nil
	}
	if prefix == "" {
		return "", nil
	}
	if !isSafeSlotDirName(prefix) {
		return "", ErrBootSetAmbiguous
	}
	return prefix, nil
}

// trialSlotName parses tryboot.txt's Pi 4-applicable os_prefix and validates
// that it names a recognized trial slot (bs-<id>, legacy trial, or slot-a/slot-b).
func (a *Pi4BootSetAdapter) trialSlotName() (string, error) {
	// Inspect tryboot.txt without following symlinks.
	tryPath := filepath.Join(a.bootMount, pi4TrybootFile)
	info, err := os.Lstat(tryPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrBootSetAmbiguous
	}

	// Parse Pi 4-applicable os_prefix and validate the target slot name.
	data, err := os.ReadFile(tryPath) //nolint:gosec // boot partition file managed by init
	if err != nil {
		return "", err
	}
	prefix, found := parsePi4OSPrefix(string(data))
	if !found || !isValidTrialSlotName(prefix) {
		return "", ErrBootSetAmbiguous
	}
	return prefix, nil
}

// StageBootSet hashes src, exports it into a fresh immutable bs-<id> slot, and
// writes tryboot.txt with os_prefix=<slotID>/ while leaving config.txt and the
// active slot untouched.
func (a *Pi4BootSetAdapter) StageBootSet(ctx context.Context, src *unixfs.FSHandle) error {
	// Derive the immutable slot ID from src's content digest.
	sum, err := hashBootSetTree(ctx, src)
	if err != nil {
		return err
	}
	slotID := immutableBootSetSlotID("", sum)
	return a.stageBootSetWithMeta(ctx, src, slotID, &bootSetProvenance{TreeSHA256: sum})
}

// stageBootSetWithMeta exports src (and optional durable provenance) into
// immutable slotID and then atomically replaces tryboot.txt via writeFileSynced
// without pre-deleting any existing tryboot selector.
func (a *Pi4BootSetAdapter) stageBootSetWithMeta(ctx context.Context, src *unixfs.FSHandle, slotID string, meta *bootSetProvenance) error {
	// Reject ambiguous or unsupported selectors before mutating disk, then stage immutable slotID first.
	activeSlot, err := a.activeSlotName()
	if err != nil {
		return err
	}
	if _, err := a.trialSlotName(); err != nil {
		return err
	}
	if err := stageIntoImmutableSlot(ctx, a.bootMount, slotID, src, meta, activeSlot); err != nil {
		return err
	}
	return a.writeTrialSelector(ctx, slotID)
}

// writeTrialSelector writes tryboot.txt pointing at slotName (under [all] when
// config.txt contains conditional [section] filters) while keeping config.txt unchanged.
func (a *Pi4BootSetAdapter) writeTrialSelector(_ context.Context, slotName string) error {
	// Emit tryboot.txt pointing at slotName while leaving config.txt untouched.
	if !isImmutableSlot(slotName) {
		return ErrBootSetAmbiguous
	}
	baseCfg, err := readOptionalFile(filepath.Join(a.bootMount, pi4ConfigFile))
	if err != nil {
		return err
	}
	trybootCfg := withPi4OSPrefix(baseCfg, slotName+"/")
	if err := writeFileSynced(a.bootMount, pi4TrybootFile, []byte(trybootCfg)); err != nil {
		return err
	}
	return syncDir(a.bootMount)
}

// AcceptBootSet atomically updates config.txt to os_prefix=<trialSlot>/ via a
// synced sibling rename, removes tryboot.txt, and retires older third-generation
// Spacewave slots while preserving the immediate previous active slot on disk.
func (a *Pi4BootSetAdapter) AcceptBootSet(ctx context.Context) error {
	// Require tryboot.txt to select a complete immutable slot directory.
	prevActive, err := a.activeSlotName()
	if err != nil {
		return err
	}
	trialSlot, err := a.trialSlotName()
	if err != nil {
		return err
	}
	if !isImmutableSlot(trialSlot) {
		return errors.New("pi4-boot-set: immutable tryboot selector missing")
	}
	trialInfo, err := os.Lstat(filepath.Join(a.bootMount, trialSlot))
	if err != nil || !trialInfo.IsDir() {
		return errors.Join(errors.New("pi4-boot-set: trial slot directory missing"), err)
	}

	// Atomically flip config.txt first, then remove the one-shot tryboot.txt.
	baseCfg, err := readOptionalFile(filepath.Join(a.bootMount, pi4ConfigFile))
	if err != nil {
		return err
	}
	activeCfg := withPi4OSPrefix(baseCfg, trialSlot+"/")
	if err := writeFileSynced(a.bootMount, pi4ConfigFile, []byte(activeCfg)); err != nil {
		return err
	}
	if err := syncDir(a.bootMount); err != nil {
		return err
	}
	if err := a.clearTrialSelector(ctx); err != nil {
		return err
	}

	// Retain trialSlot (now active) and prevActive (backup); retire older bs-*.
	pruneRetiredBootSets(a.bootMount, trialSlot, "", prevActive)
	return nil
}

// clearTrialSelector removes tryboot.txt and syncs bootMount.
func (a *Pi4BootSetAdapter) clearTrialSelector(_ context.Context) error {
	// Remove tryboot.txt if present and flush directory entries.
	err := os.Remove(filepath.Join(a.bootMount, pi4TrybootFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(a.bootMount)
}

// RollbackBootSet removes tryboot.txt first and then retires a failed immutable
// bs-* slot via trash-* while leaving config.txt and the active slot intact.
func (a *Pi4BootSetAdapter) RollbackBootSet(ctx context.Context) error {
	// Read both selectors and refuse to ever delete the active slot.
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

	// Remove tryboot.txt before retiring the failed immutable slot via trash-*.
	if err := a.clearTrialSelector(ctx); err != nil {
		return err
	}
	if isImmutableSlot(trialSlot) {
		return retireSlotDir(a.bootMount, trialSlot)
	}
	return nil
}

// isPi4ApplicableSection reports whether a lowercased Raspberry Pi config.txt
// conditional section header applies to a Raspberry Pi 4B.
func isPi4ApplicableSection(section string) bool {
	return section == "[all]" || section == "[pi4]"
}

// parsePi4OSPrefix returns the last Pi 4B-applicable os_prefix value in cfg
// (respecting [section] filters such as [all], [pi4], [cm4], [pi5], [none])
// with trailing slashes stripped, and whether one was present.
func parsePi4OSPrefix(cfg string) (string, bool) {
	// Follow Raspberry Pi 4B GPU firmware section evaluation and last-wins rules.
	section := "[all]"
	var value string
	found := false
	for line := range strings.SplitSeq(cfg, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section = strings.ToLower(trimmed)
			continue
		}
		if !isPi4ApplicableSection(section) {
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, "os_prefix="); ok {
			if idx := strings.IndexByte(rest, '#'); idx >= 0 {
				rest = rest[:idx]
			}
			value = strings.TrimRight(strings.TrimSpace(rest), "/")
			found = true
		}
	}
	return value, found
}

// withPi4OSPrefix returns config.txt contents with Pi 4-applicable os_prefix
// set to prefix while preserving all other lines and non-Pi-4 conditional
// sections. Whenever existing contains conditional [section] headers and does
// not end in [all], it emits [all] before os_prefix so Pi 4B firmware always
// applies the directive unconditionally.
func withPi4OSPrefix(existing, prefix string) string {
	// Strip only Pi 4-applicable os_prefix= lines while tracking conditional sections.
	section := "[all]"
	hasSections := false
	var kept []string
	for line := range strings.SplitSeq(existing, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section = strings.ToLower(trimmed)
			hasSections = true
			kept = append(kept, line)
			continue
		}
		if isPi4ApplicableSection(section) && strings.HasPrefix(trimmed, "os_prefix=") {
			continue
		}
		kept = append(kept, line)
	}

	// Trim trailing blank lines and emit [all] if a non-[all] section is open.
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}
	if hasSections && section != "[all]" {
		kept = append(kept, "[all]")
	}
	kept = append(kept, "os_prefix="+prefix)
	return strings.Join(kept, "\n") + "\n"
}

// readOptionalFile reads path and returns "" when the file does not exist.
func readOptionalFile(path string) (string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // boot partition file managed by init
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// writeFileSynced writes data to a temporary file in dir, syncs it, and
// atomically renames it to filepath.Join(dir, name).
func writeFileSynced(dir, name string, data []byte) error {
	// Create a sibling temporary file so rename stays atomic on the FAT32 mount.
	tmp, err := os.CreateTemp(dir, name+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// _ are type assertions.
var (
	_ BootSetAdapter           = (*Pi4BootSetAdapter)(nil)
	_ provenanceBootSetAdapter = (*Pi4BootSetAdapter)(nil)
	_ slotBootSetAdapter       = (*Pi4BootSetAdapter)(nil)
)
