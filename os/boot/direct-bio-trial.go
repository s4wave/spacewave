//go:build linux

package boot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	"golang.org/x/sys/unix"
)

// RunDirectBioTrial verifies Stage 2 split-plane direct-bio reads on a real
// Linux block device (blockDev, e.g. /dev/vda) inside KVM QEMU:
//  1. Cold read of a 4 MiB mapped file achieves 0 userspace ring readpages and
//     matches SHA-256 via in-kernel direct bio + crypto_shash("sha256").
//  2. A corrupted expected_hash extent returns EIO and increments
//     direct_bio_hash_errors without caching bad data.
//  3. InvalidateExtents + ChunkPinBarrier.Unpin unblocks compaction and falls
//     back cleanly to the Stage 1 mmap ring.
func RunDirectBioTrial(ctx context.Context, workDir, blockDev string) error {
	// Prepare a deterministic 4 MiB payload and a 128 KiB bad-hash file on disk.
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	const (
		chunkSize = 128 << 10
		numChunks = 32
		totalSize = chunkSize * numChunks
	)
	payload := make([]byte, totalSize)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xff)
	}
	wantDigest := sha256.Sum256(payload)

	// Write payload at offset 0 and a 128 KiB block at offset totalSize on blockDev.
	devFile, err := os.OpenFile(blockDev, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = devFile.Close() }()
	if _, err := devFile.WriteAt(payload, 0); err != nil {
		return err
	}
	if _, err := devFile.WriteAt(payload[:chunkSize], totalSize); err != nil {
		return err
	}
	if err := devFile.Sync(); err != nil {
		return err
	}

	// Create matching files in a backing billy dir mounted via s4fs.
	srcDir := filepath.Join(workDir, "src")
	mntDir := filepath.Join(workDir, "mnt")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(srcDir, "frozen.bin"), payload, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(srcDir, "corrupt.bin"), payload[:chunkSize], 0o644); err != nil {
		return err
	}

	// Mount s4fs over the backing directory and start the Stage 1 ring server.
	root := unixfs_billy.NewBillyFSCursor(osfs.New(srcDir), "")
	handle, err := unixfs.NewFSHandle(root)
	if err != nil {
		return err
	}
	mnt, err := MountS4FSHandle(ctx, "/dev/s4fs", mntDir, handle, 4, true)
	if err != nil {
		return err
	}
	defer func() { _ = mnt.Close() }()

	// Stat both files through s4fs to assign kernel inodes, then bind blockDev.
	frozenIno, err := statInode(filepath.Join(mntDir, "frozen.bin"))
	if err != nil {
		return err
	}
	corruptIno, err := statInode(filepath.Join(mntDir, "corrupt.bin"))
	if err != nil {
		return err
	}
	if err := unixfs_s4fs.SetBackingFD(mnt.Dev(), devFile); err != nil {
		return err
	}

	// Pin chunks in ChunkPinBarrier and register 32 x 128 KiB verified extents.
	barrier := s4db.NewChunkPinBarrier()
	pinGen := barrier.Pin(1)
	for i := range numChunks {
		off := uint64(i * chunkSize) //nolint:gosec // non-negative offset
		h := sha256.Sum256(payload[off : off+chunkSize])
		ext := unixfs_s4fs.ExtentMapping{
			Inode:        frozenIno,
			FileOffset:   off,
			DiskOffset:   off,
			Length:       chunkSize,
			Flags:        unixfs_s4fs.ExtentFlagVerifySHA256,
			PinGen:       pinGen,
			ExpectedHash: h,
		}
		if err := unixfs_s4fs.RegisterExtent(mnt.Dev(), ext); err != nil {
			return err
		}
	}

	// Register one intentionally wrong hash on corrupt.bin to verify EIO.
	badHash := sha256.Sum256([]byte("wrong-content"))
	if err := unixfs_s4fs.RegisterExtent(mnt.Dev(), unixfs_s4fs.ExtentMapping{
		Inode:        corruptIno,
		FileOffset:   0,
		DiskOffset:   totalSize,
		Length:       chunkSize,
		Flags:        unixfs_s4fs.ExtentFlagVerifySHA256,
		PinGen:       pinGen,
		ExpectedHash: badHash,
	}); err != nil {
		return err
	}

	// Drop page cache and measure a cold read of frozen.bin via direct bio.
	_ = os.WriteFile("/proc/sys/vm/drop_caches", []byte("1\n"), 0o200)
	before, err := unixfs_s4fs.ReadKernelStats(mnt.Dev())
	if err != nil {
		return err
	}
	t0 := time.Now()
	got, err := os.ReadFile(filepath.Join(mntDir, "frozen.bin"))
	elapsedMs := time.Since(t0).Milliseconds()
	if err != nil {
		return err
	}

	// Verify SHA-256 and assert zero userspace ring readpages on the cold read.
	after, err := unixfs_s4fs.ReadKernelStats(mnt.Dev())
	if err != nil {
		return err
	}
	gotDigest := sha256.Sum256(got)
	if !bytes.Equal(gotDigest[:], wantDigest[:]) {
		return errors.New("direct-bio digest mismatch")
	}
	ringReadDelta := after.RingReadPages - before.RingReadPages
	directHits := after.DirectBioHits - before.DirectBioHits
	if directHits < numChunks || ringReadDelta != 0 {
		return errors.New("direct-bio mismatch: hits=" + strconv.FormatUint(directHits, 10) +
			" ring_reads=" + strconv.FormatUint(ringReadDelta, 10) +
			" active_extents=" + strconv.FormatUint(after.ActiveExtents, 10) +
			" hash_errs=" + strconv.FormatUint(after.DirectBioHashErrors, 10) +
			" frozen_ino=" + strconv.FormatUint(frozenIno, 10))
	}

	// Verify that reading corrupt.bin returns EIO and increments hash errors.
	if _, cerr := os.ReadFile(filepath.Join(mntDir, "corrupt.bin")); cerr == nil {
		return errors.New("corrupt extent unexpectedly succeeded")
	}
	afterBad, err := unixfs_s4fs.ReadKernelStats(mnt.Dev())
	if err != nil {
		return err
	}
	if afterBad.DirectBioHashErrors == 0 {
		return errors.New("expected direct_bio_hash_errors > 0")
	}

	// Invalidate extents, unpin chunk 1, and verify WaitUnpinned unblocks.
	if err := unixfs_s4fs.InvalidateExtents(mnt.Dev(), 0); err != nil {
		return err
	}
	barrier.Unpin(1)
	if err := barrier.WaitUnpinned(ctx, 1); err != nil {
		return err
	}

	// Drop cache and confirm reads now fall back to the Stage 1 mmap ring.
	_ = os.WriteFile("/proc/sys/vm/drop_caches", []byte("1\n"), 0o200)
	fallbackBytes, err := os.ReadFile(filepath.Join(mntDir, "frozen.bin"))
	if err != nil {
		return err
	}
	if fbDigest := sha256.Sum256(fallbackBytes); !bytes.Equal(fbDigest[:], wantDigest[:]) {
		return errors.New("fallback ring digest mismatch")
	}
	afterFallback, err := unixfs_s4fs.ReadKernelStats(mnt.Dev())
	if err != nil {
		return err
	}
	if afterFallback.RingReadPages <= afterBad.RingReadPages {
		return errors.New("expected Stage 1 ring fallback after extent invalidation")
	}

	// Print machine-checkable proof of zero userspace round trips on direct bio.
	println("DIRECT_BIO_TRIAL_PASS cold_4m_ms=" + strconv.FormatInt(elapsedMs, 10) +
		" direct_hits=" + strconv.FormatUint(directHits, 10) +
		" ring_read_delta=" + strconv.FormatUint(ringReadDelta, 10) +
		" hash_errs=" + strconv.FormatUint(afterBad.DirectBioHashErrors, 10) +
		" fallback_ring_reads=" + strconv.FormatUint(afterFallback.RingReadPages-afterBad.RingReadPages, 10) +
		" digest=" + hex.EncodeToString(gotDigest[:8]))
	return nil
}

// statInode returns the Linux inode number for path.
func statInode(path string) (uint64, error) {
	// Stat path via unix.Stat to obtain its kernel inode number.
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, err
	}
	return st.Ino, nil
}
