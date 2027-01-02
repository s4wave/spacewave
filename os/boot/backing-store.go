//go:build linux

package boot

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// ext4IocResizeFS is EXT4_IOC_RESIZE_FS, _IOW('f', 16, __u64).
	ext4IocResizeFS = 0x40086610
	// blkGetSize64 is BLKGETSIZE64, _IOR(0x12, 114, size_t).
	blkGetSize64 = 0x80081272
	// blkPG is BLKPG, _IO(0x12, 105).
	blkPG = 0x1269
	// blkPGResizePartition is BLKPG_RESIZE_PARTITION.
	blkPGResizePartition = 3
	// btrfsIocResize is BTRFS_IOC_RESIZE, kept only for legacy Btrfs fixtures.
	btrfsIocResize = 0x50009403
)

// blkpgIoctlArg matches Linux struct blkpg_ioctl_arg on 64-bit platforms.
type blkpgIoctlArg struct {
	op      int32
	flags   int32
	datalen int32
	_       int32
	data    uintptr
}

// blkpgPartition matches Linux struct blkpg_partition.
type blkpgPartition struct {
	start   int64
	length  int64
	pno     int32
	devname [64]byte
	volname [64]byte
}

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
	if err := os.MkdirAll("/store", 0o700); err != nil {
		return err
	}

	// Resolve the backing block device (explicit env var or virtio/MMC/NVMe/SATA).
	backingDev, err := waitForBackingDevice(10 * time.Second)
	if err != nil {
		return err
	}

	// Expand the backing partition entry to fill the SD card / disk on first boot
	// so raw image flashes never require host-side sfdisk/parted resizing.
	if err := expandBackingPartition(backingDev); err != nil {
		println("SPACEWAVE_OS_PART_EXPAND_SKIP device=" + backingDev + " err=" + err.Error())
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

	// Mount the board's FAT32 boot partition at /boot-set when present so OTA
	// staging and trial acceptance can update kernel/initramfs via Pi4BootSetAdapter.
	mountBootSetPartition(backingDev)

	// Configuration uses a distinct disk mounted as ext4 (or legacy btrfs).
	if configuration {
		if err := os.MkdirAll("/config-store", 0o700); err != nil {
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

// expandBackingPartition expands an MBR last-partition backing store to fill
// its parent disk and notifies the kernel via BLKPG_RESIZE_PARTITION before
// mounting, so growExt4 immediately grows ext4 across the full card.
func expandBackingPartition(devPath string) error {
	// Only operate on partitioned block devices (raw disks like /dev/vda have no partition file).
	devName := filepath.Base(devPath)
	sysPart := filepath.Join("/sys/class/block", devName)
	partNum, ok, err := readSysMBRPartition(filepath.Join(sysPart, "partition"))
	if err != nil || !ok {
		return err
	}
	startSector, ok, err := readSysUint64(filepath.Join(sysPart, "start"))
	if err != nil || !ok {
		return err
	}

	// Resolve the parent whole-disk name via /sys/class/block/<part>'s symlink.
	resolved, err := filepath.EvalSymlinks(sysPart)
	if err != nil {
		return err
	}
	parentName := filepath.Base(filepath.Dir(resolved))
	diskSectors, ok, err := readSysUint64(filepath.Join("/sys/class/block", parentName, "size"))
	if err != nil || !ok {
		return err
	}

	// Read sector 0 of the parent disk and expand the MBR entry if applicable.
	parentDev := filepath.Join("/dev", parentName)
	disk, err := os.OpenFile(parentDev, os.O_RDWR, 0) //nolint:gosec // parent block device resolved from /sys/class/block
	if err != nil {
		return err
	}
	defer func() { _ = disk.Close() }()

	// Compute the expanded MBR sector count and persist sector 0 when changed.
	mbr := make([]byte, mbrSectorSize)
	if _, err := disk.ReadAt(mbr, 0); err != nil {
		return err
	}
	newSectors, changed, err := expandMBRPartition(mbr, int(partNum), startSector, diskSectors)
	if err != nil || !changed {
		return err
	}
	if _, err := disk.WriteAt(mbr, 0); err != nil {
		return err
	}
	if err := disk.Sync(); err != nil {
		return err
	}

	// Inform the kernel of the new partition size so BLKGETSIZE64 sees it immediately.
	part := blkpgPartition{
		start:  int64(startSector * mbrSectorSize), //nolint:gosec // bounded by MBR disk size
		length: int64(newSectors * mbrSectorSize),  //nolint:gosec // bounded by MBR disk size
		pno:    partNum,
	}
	arg := blkpgIoctlArg{
		op:      blkPGResizePartition,
		datalen: int32(unsafe.Sizeof(part)), //nolint:gosec // fixed struct size
		data:    uintptr(unsafe.Pointer(&part)),
	}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, disk.Fd(), blkPG, uintptr(unsafe.Pointer(&arg))) //nolint:gosec // fixed ioctl pointer
	if errno != 0 {
		return errors.Join(errors.New("blkpg resize "+devPath), errno)
	}
	println("SPACEWAVE_OS_PART_EXPANDED device=" + devPath + " sectors=" + strconv.FormatUint(newSectors, 10))
	return nil
}

// readSysMBRPartition reads a primary MBR partition number (1..4) from a sysfs
// partition attribute, returning ok=false when absent or outside 1..4.
func readSysMBRPartition(path string) (int32, bool, error) {
	partNum, ok, err := readSysUint64(path)
	if err != nil || !ok {
		return 0, false, err
	}
	if partNum < 1 || partNum > mbrMaxPartitions {
		return 0, false, nil
	}
	return int32(partNum), true, nil
}

// readSysUint64 reads a decimal integer sysfs attribute, returning ok=false when absent.
func readSysUint64(path string) (uint64, bool, error) {
	// Read the sysfs file, treating missing attributes as absent.
	data, err := os.ReadFile(path) //nolint:gosec // fixed /sys/class/block path
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}

	// Parse the trimmed decimal integer.
	val, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, false, err
	}
	return val, true, nil
}

// mountBootSetPartition mounts the p1 sibling of a p2 backing device (such as
// /dev/mmcblk0p1) at /boot-set as vfat when SPACEWAVE_OS_BOOT_SET_SELECTOR=1
// is set and the sibling partition exists. Default-off skips mounting FAT media
// completely so production devices never expose or mutate the boot partition.
func mountBootSetPartition(backingDev string) {
	// Resolve the p1 sibling of a partitioned backing device.
	if !strings.HasSuffix(backingDev, "p2") {
		return
	}
	bootDev := strings.TrimSuffix(backingDev, "p2") + "p1"
	if _, err := os.Stat(bootDev); err != nil { //nolint:gosec // sibling /dev partition path
		return
	}
	if !BootSetSelectorEnabled() {
		println("SPACEWAVE_OS_BOOT_MOUNT_SKIP device=" + bootDev + " reason=selector-disabled")
		return
	}

	// Mount vfat at /boot-set; non-fatal if absent or already mounted.
	if err := os.MkdirAll(BootSetMountPath, 0o700); err != nil {
		return
	}
	if err := unix.Mount(bootDev, BootSetMountPath, "vfat", unix.MS_NOATIME, ""); err != nil && !errors.Is(err, unix.EBUSY) {
		println("SPACEWAVE_OS_BOOT_MOUNT_SKIP device=" + bootDev + " err=" + err.Error())
		return
	}
	println("SPACEWAVE_OS_BOOT_MOUNTED device=" + bootDev + " path=" + BootSetMountPath)
}

// RebootSystem restarts the machine, passing "0 tryboot" via LINUX_REBOOT_CMD_RESTART2
// when a Pi 4 tryboot.txt is currently mounted on /boot-set. Callers that
// unmount /boot-set before rebooting should capture ShouldTrybootReboot() prior
// to unmount and invoke RebootSystemWithTryboot instead.
func RebootSystem() error {
	return RebootSystemWithTryboot(ShouldTrybootReboot())
}

// RebootSystemWithTryboot restarts the machine, passing Pi 4's one-shot
// "0 tryboot" command via LINUX_REBOOT_CMD_RESTART2 only when tryboot is true
// and SPACEWAVE_OS_BOOT_SET_SELECTOR=1 is enabled.
func RebootSystemWithTryboot(tryboot bool) error {
	// Use Pi 4's native tryboot flag only when explicitly opted in and requested.
	if tryboot && BootSetSelectorEnabled() {
		println("SPACEWAVE_OS_REBOOT_TRYBOOT")
		arg := []byte("0 tryboot\x00")
		_, _, errno := unix.Syscall6(
			unix.SYS_REBOOT,
			unix.LINUX_REBOOT_MAGIC1,
			unix.LINUX_REBOOT_MAGIC2,
			unix.LINUX_REBOOT_CMD_RESTART2,
			uintptr(unsafe.Pointer(&arg[0])), //nolint:gosec // NUL-terminated reboot arg
			0,
			0,
		)
		if errno == 0 {
			return nil
		}
	}
	return unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART)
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
