package boot

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"sort"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// BootSetAdapter stages and rolls back a board's boot set (kernel, firmware,
// device tree, initramfs) for a target platform such as Pi FAT32, rEFInd, or
// a QEMU boot directory.
type BootSetAdapter interface {
	// StageBootSet stages the files in src for the next trial boot without
	// destroying the currently accepted boot set.
	StageBootSet(ctx context.Context, src *unixfs.FSHandle) error
	// RollbackBootSet restores the previously accepted boot set after a failed
	// trial boot.
	RollbackBootSet(ctx context.Context) error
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
			trialSum, err := hashBootSetTree(ctx, trialBoot)
			if err != nil {
				return false, err
			}
			if accSum == trialSum {
				return false, nil
			}
		}
	}

	// Stage the changed boot set through the target board adapter.
	if err := adapter.StageBootSet(ctx, trialBoot); err != nil {
		return false, err
	}
	return true, nil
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
