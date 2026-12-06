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

// pi4ActiveDir names the active boot-set prefix directory on the FAT32 boot partition.
const pi4ActiveDir = "active"

// pi4TrialDir names the staged trial boot-set prefix directory on the FAT32 boot partition.
const pi4TrialDir = "trial"

// pi4PrevDir names the backup prefix directory retained when accepting a trial boot set.
const pi4PrevDir = "prev"

// Pi4BootSetAdapter stages, accepts, and rolls back a Raspberry Pi 4 FAT32 boot
// partition using the Pi 4 firmware's native tryboot.txt and os_prefix support.
// Staging writes <bootMount>/trial/ and <bootMount>/tryboot.txt without touching
// config.txt or <bootMount>/active/, so an unbootable trial falls back cleanly
// on the next power cycle.
type Pi4BootSetAdapter struct {
	// bootMount is the mounted FAT32 boot partition path (for example /boot/firmware).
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

// StageBootSet exports src into <bootMount>/trial/ and writes tryboot.txt with
// os_prefix=trial/ while leaving config.txt and <bootMount>/active/ untouched.
func (a *Pi4BootSetAdapter) StageBootSet(ctx context.Context, src *unixfs.FSHandle) error {
	// Ensure the boot mount exists and export the trial boot set into a temp dir.
	if err := os.MkdirAll(a.bootMount, 0o755); err != nil { //nolint:gosec // boot partition owned by init
		return err
	}
	tmpDir, err := os.MkdirTemp(a.bootMount, "stage-*")
	if err != nil {
		return err
	}
	if err := exportDirSynced(ctx, tmpDir, src); err != nil {
		_ = os.RemoveAll(tmpDir)
		return err
	}

	// Atomically publish the staged directory at <bootMount>/trial.
	trialPath := filepath.Join(a.bootMount, pi4TrialDir)
	if err := os.RemoveAll(trialPath); err != nil {
		_ = os.RemoveAll(tmpDir)
		return err
	}
	if err := os.Rename(tmpDir, trialPath); err != nil {
		_ = os.RemoveAll(tmpDir)
		return err
	}

	// Write tryboot.txt pointing at trial/ while keeping config.txt unchanged.
	baseCfg, err := readOptionalFile(filepath.Join(a.bootMount, pi4ConfigFile))
	if err != nil {
		return err
	}
	trybootCfg := withPi4OSPrefix(baseCfg, pi4TrialDir+"/")
	if err := writeFileSynced(a.bootMount, pi4TrybootFile, []byte(trybootCfg)); err != nil {
		return err
	}
	return syncDir(a.bootMount)
}

// AcceptBootSet promotes <bootMount>/trial/ to <bootMount>/active/ (retaining
// any previous active directory as <bootMount>/prev/), updates config.txt to
// os_prefix=active/, and removes tryboot.txt.
func (a *Pi4BootSetAdapter) AcceptBootSet(_ context.Context) error {
	// Require a staged trial directory before rotating active boot files.
	trialPath := filepath.Join(a.bootMount, pi4TrialDir)
	if _, err := os.Stat(trialPath); err != nil {
		return errors.Join(errors.New("pi4-boot-set: trial directory missing"), err)
	}

	// Rotate any existing active directory to prev and promote trial to active.
	activePath := filepath.Join(a.bootMount, pi4ActiveDir)
	prevPath := filepath.Join(a.bootMount, pi4PrevDir)
	if _, err := os.Stat(activePath); err == nil {
		if err := os.RemoveAll(prevPath); err != nil {
			return err
		}
		if err := os.Rename(activePath, prevPath); err != nil {
			return err
		}
	}
	if err := os.Rename(trialPath, activePath); err != nil {
		return err
	}

	// Point config.txt at active/ and remove the one-shot tryboot.txt.
	baseCfg, err := readOptionalFile(filepath.Join(a.bootMount, pi4ConfigFile))
	if err != nil {
		return err
	}
	activeCfg := withPi4OSPrefix(baseCfg, pi4ActiveDir+"/")
	if err := writeFileSynced(a.bootMount, pi4ConfigFile, []byte(activeCfg)); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(a.bootMount, pi4TrybootFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(a.bootMount)
}

// RollbackBootSet removes tryboot.txt and <bootMount>/trial/ while leaving
// config.txt and <bootMount>/active/ intact.
func (a *Pi4BootSetAdapter) RollbackBootSet(_ context.Context) error {
	// Remove tryboot.txt and the failed trial directory, then sync bootMount.
	if err := os.Remove(filepath.Join(a.bootMount, pi4TrybootFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.RemoveAll(filepath.Join(a.bootMount, pi4TrialDir)); err != nil {
		return err
	}
	return syncDir(a.bootMount)
}

// withPi4OSPrefix returns config.txt contents with os_prefix set to prefix,
// preserving all other board configuration lines.
func withPi4OSPrefix(existing, prefix string) string {
	// Keep non-os_prefix lines from existing config.txt intact.
	var kept []string
	for _, line := range strings.Split(existing, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "os_prefix=") {
			continue
		}
		kept = append(kept, line)
	}

	// Trim trailing blank lines before appending os_prefix.
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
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

// _ is a type assertion.
var _ BootSetAdapter = (*Pi4BootSetAdapter)(nil)
