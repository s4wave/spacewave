//go:build linux

package boot

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// ext4IocResizeFS is EXT4_IOC_RESIZE_FS, _IOW('f', 16, __u64).
	ext4IocResizeFS = 0x40086610
	// blkGetSize64 is BLKGETSIZE64, _IOR(0x12, 114, size_t).
	blkGetSize64 = 0x80081272
	// btrfsIocResize is BTRFS_IOC_RESIZE, kept only for legacy Btrfs fixtures.
	btrfsIocResize = 0x50009403
)

// btrfsVolArgs is struct btrfs_ioctl_vol_args for legacy Btrfs fixtures.
type btrfsVolArgs struct {
	// fd is unused by resize.
	fd int64
	// name holds the NUL-terminated resize amount.
	name [4088]byte
}

// PrepareBackingStore loads at most sixteen matching, dependency-ordered kernel
// modules from the initramfs, then mounts /dev/vda as ext4 (no Btrfs CoW or
// double checksumming beneath s4db) and grows it to fill the disk.
func PrepareBackingStore(persistent, configuration bool) error {
	// A configuration disk is attached only alongside the persistent system.
	if configuration && !persistent {
		return errors.New("configuration requires persistent backing")
	}

	// Packaging prefixes modules with their dependency order. ReadDir sorts
	// them.
	modules, err := os.ReadDir("/modules")
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(modules) > 16 {
		return errors.New("experiment module limit exceeded")
	}
	for _, entry := range modules {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".ko" {
			return errors.New("expected dependency-ordered uncompressed kernel modules")
		}
		file, err := os.Open(filepath.Join("/modules", entry.Name()))
		if err != nil {
			return err
		}
		err = unix.FinitModule(int(file.Fd()), "", 0)
		err = errors.Join(err, file.Close())
		if err != nil {
			return errors.Join(errors.New(entry.Name()), err)
		}
	}

	// Either s4fs (preferred) or FUSE must be available before mounting roots.
	if _, err := os.Stat("/dev/s4fs"); err != nil {
		if _, fuseErr := os.Stat("/dev/fuse"); fuseErr != nil {
			return err
		}
	}
	if !persistent {
		return nil
	}
	if err := os.Mkdir("/store", 0o700); err != nil {
		return err
	}

	// Resolve the backing block device (explicit env var or virtio/MMC/NVMe/SATA).
	backingDev, err := waitForBackingDevice(10 * time.Second)
	if err != nil {
		return err
	}

	// Mount backingDev as ext4 (preferred, no CoW beneath s4db), falling back
	// to btrfs only for legacy disk images.
	fsType := "ext4"
	if err := unix.Mount(backingDev, "/store", "ext4", unix.MS_NOATIME, ""); err != nil {
		if berr := unix.Mount(backingDev, "/store", "btrfs", unix.MS_NOATIME, ""); berr != nil {
			return err
		}
		fsType = "btrfs"
	}
	println("SPACEWAVE_OS_BACKING_MOUNTED device=" + backingDev + " fs=" + fsType)
	if err := growBackingStore(backingDev, "/store", fsType); err != nil {
		return err
	}

	// Configuration uses a distinct disk mounted as ext4 (or legacy btrfs).
	if configuration {
		if err := os.Mkdir("/config-store", 0o700); err != nil {
			return err
		}
		cfgFS := "ext4"
		if err := unix.Mount("/dev/vdb", "/config-store", "ext4", unix.MS_NOATIME, ""); err != nil {
			if berr := unix.Mount("/dev/vdb", "/config-store", "btrfs", unix.MS_NOATIME, ""); berr != nil {
				return err
			}
			cfgFS = "btrfs"
		}
		println("SPACEWAVE_OS_BACKING_MOUNTED device=/dev/vdb fs=" + cfgFS)
	}
	return nil
}

// growBackingStore grows the filesystem mounted at path to fill devPath so an
// image written at its content's size expands on first boot.
func growBackingStore(devPath, path, fsType string) error {
	// Dispatch online resize by filesystem type.
	if fsType == "ext4" {
		if err := growExt4(devPath, path); err != nil {
			return err
		}
	} else {
		if err := growBtrfs(path); err != nil {
			return err
		}
	}

	// Report the size the data Volume's reserve sees.
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return err
	}
	println("SPACEWAVE_OS_BACKING_GROWN path=" + path + " bytes=" + strconv.FormatUint(st.Blocks*uint64(st.Bsize), 10)) //nolint:gosec // Bsize is positive.
	return nil
}

// growExt4 expands an online ext4 filesystem at path to match devPath's size.
func growExt4(devPath, path string) error {
	// Query the raw block device's byte size via BLKGETSIZE64.
	devFile, err := os.Open(devPath)
	if err != nil {
		return err
	}
	var devBytes uint64
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, devFile.Fd(), blkGetSize64, uintptr(unsafe.Pointer(&devBytes))) //nolint:gosec // fixed ioctl pointer
	_ = devFile.Close()
	if errno != 0 {
		return errors.Join(errors.New("blkgetsize64 "+devPath), errno)
	}

	// Compare the device's block count against the mounted ext4 size.
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return err
	}
	targetBlocks := devBytes / uint64(st.Bsize) //nolint:gosec // Bsize is positive.
	if targetBlocks <= st.Blocks {
		return nil
	}

	// Issue EXT4_IOC_RESIZE_FS to grow the online filesystem to targetBlocks.
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	_, _, errno = unix.Syscall(unix.SYS_IOCTL, dir.Fd(), ext4IocResizeFS, uintptr(unsafe.Pointer(&targetBlocks))) //nolint:gosec // fixed ioctl pointer
	closeErr := dir.Close()
	if errno != 0 {
		return errors.Join(errors.New("ext4 resize "+path), errno)
	}
	return closeErr
}

// growBtrfs resizes a legacy Btrfs filesystem mounted at path to max.
func growBtrfs(path string) error {
	// Issue BTRFS_IOC_RESIZE with "max" for legacy fixtures.
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	args := &btrfsVolArgs{}
	copy(args.name[:], "max")
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, dir.Fd(), btrfsIocResize, uintptr(unsafe.Pointer(args))) //nolint:gosec // fixed ioctl pointer
	err = dir.Close()
	if errno != 0 {
		return errors.Join(errors.New("grow "+path), errno)
	}
	return err
}

// waitForBackingDevice returns SPACEWAVE_OS_BACKING_DEV if set, otherwise waits
// up to timeout for the first present virtio, SD/MMC, NVMe, or SATA store
// partition to appear in /dev.
func waitForBackingDevice(timeout time.Duration) (string, error) {
	// Build the ordered candidate list, honoring SPACEWAVE_OS_BACKING_DEV first.
	candidates := []string{"/dev/vda", "/dev/mmcblk0p2", "/dev/nvme0n1p2", "/dev/sda2"}
	if explicit := os.Getenv("SPACEWAVE_OS_BACKING_DEV"); explicit != "" {
		candidates = []string{explicit}
	}

	// Poll /dev briefly so slow MMC/USB buses finish enumerating after boot.
	deadline := time.Now().Add(timeout)
	for {
		for _, dev := range candidates {
			if _, err := os.Stat(dev); err == nil { //nolint:gosec // kernel cmdline or fixed /dev path
				return dev, nil
			}
		}
		if time.Now().After(deadline) {
			return "", errors.New("backing store block device not found: " + candidates[0])
		}
		//gostyle:timer external
		time.Sleep(100 * time.Millisecond)
	}
}
