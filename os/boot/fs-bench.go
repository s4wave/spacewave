//go:build linux

package boot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_fuse "github.com/s4wave/spacewave/db/unixfs/fuse"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// benchResult records timings for one filesystem benchmark pass.
type benchResult struct {
	name      string
	writeMs   int64
	warmMs    int64
	coldMs    int64
	smallMs   int64
	digestHex string
}

// RunFSBench runs an identical read/write benchmark over FUSE and s4fs inside
// workDir and prints the side-by-side comparison.
func RunFSBench(ctx context.Context, le *logrus.Entry, workDir string) error {
	// Prepare a fusermount3 symlink for bazil/fuse inside workDir.
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(binDir, "fusermount3"))
	if err := os.Symlink(exe, filepath.Join(binDir, "fusermount3")); err != nil {
		return err
	}
	_ = os.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	// Run the FUSE baseline first on its own backing directory.
	println("BENCH_STAGE: fuse_start")
	if err := runFuseBench(ctx, le, exe, workDir); err != nil {
		return err
	}

	// Run the s4fs pass on an identical backing directory.
	println("BENCH_STAGE: s4fs_start")
	if err := runS4FSBench(ctx, exe, workDir); err != nil {
		return err
	}

	// Report overall pass once both filesystems complete cleanly.
	println("FS_BENCH_PASS")
	return nil
}

// RunBenchWorkload runs the mounted read/write benchmark in a child process.
func RunBenchWorkload(name, mntDir string) error {
	// Execute the workload against mntDir and emit its structured timing line.
	res, err := runMountedWorkload(name, mntDir)
	if err != nil {
		return err
	}
	printBenchLine(res)
	return nil
}

// runFuseBench mounts a writable UnixFS cursor over FUSE and benchmarks it.
func runFuseBench(ctx context.Context, le *logrus.Entry, exe, workDir string) error {
	// Create backing and mount directories and mount FUSE read/write.
	backDir := filepath.Join(workDir, "fuse-back")
	mntDir := filepath.Join(workDir, "fuse-mnt")
	if err := os.MkdirAll(backDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(mntDir, 0o755); err != nil {
		return err
	}
	h, err := unixfs.NewFSHandle(unixfs_billy.NewBillyFSCursor(osfs.New(backDir), ""))
	if err != nil {
		return err
	}
	defer h.Release()

	// Mount FUSE and run its serve loop in a background goroutine.
	rfs, err := unixfs_fuse.Mount(ctx, le, mntDir, h, true, false, nil)
	if err != nil {
		return err
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = rfs.Serve()
		rfs.Close()
	}()

	// Execute the benchmark workload in a child process and unmount cleanly.
	cmd := exec.CommandContext(ctx, exe, "bench-work", "fuse", mntDir)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	benchErr := cmd.Run()
	_ = unix.Unmount(mntDir, 0)
	<-served
	return benchErr
}

// runS4FSBench mounts a writable UnixFS cursor over s4fs and benchmarks it.
func runS4FSBench(ctx context.Context, exe, workDir string) error {
	// Create backing and mount directories and mount s4fs read/write.
	backDir := filepath.Join(workDir, "s4fs-back")
	mntDir := filepath.Join(workDir, "s4fs-mnt")
	if err := os.MkdirAll(backDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(mntDir, 0o755); err != nil {
		return err
	}

	// Mount s4fs read/write over /dev/s4fs.
	cursor := unixfs_billy.NewBillyFSCursor(osfs.New(backDir), "")
	mnt, err := MountS4FS(ctx, "/dev/s4fs", mntDir, cursor, 4, false)
	if err != nil {
		return err
	}

	// Execute the benchmark workload in a child process and close the mount.
	cmd := exec.CommandContext(ctx, exe, "bench-work", "s4fs", mntDir)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	benchErr := cmd.Run()
	closeErr := mnt.Close()
	if benchErr != nil {
		return benchErr
	}
	return closeErr
}

// runMountedWorkload runs sequential write+fsync, warm read, cold read, and
// small-file create/write/read/unlink against mntDir.
func runMountedWorkload(name, mntDir string) (benchResult, error) {
	// Prepare a deterministic 8 MiB payload (128 x 64 KiB chunks).
	const totalBytes = 8 * 1024 * 1024
	const chunkSize = 64 * 1024
	chunk := make([]byte, chunkSize)
	for i := range chunk {
		chunk[i] = byte((i*31 + 17) & 0xff)
	}
	blobPath := filepath.Join(mntDir, "bench.bin")

	// Measure sequential 8 MiB write + fsync.
	println("BENCH_STAGE: " + name + "_write")
	t0 := time.Now()
	f, err := os.OpenFile(blobPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return benchResult{}, err
	}
	for written := 0; written < totalBytes; written += chunkSize {
		if _, err := f.Write(chunk); err != nil {
			_ = f.Close()
			return benchResult{}, err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return benchResult{}, err
	}
	if err := f.Close(); err != nil {
		return benchResult{}, err
	}
	writeMs := time.Since(t0).Milliseconds()

	// Measure warm sequential read + SHA-256 (page cache hot).
	println("BENCH_STAGE: " + name + "_warm_read")
	t1 := time.Now()
	warmDigest, err := sha256File(blobPath)
	if err != nil {
		return benchResult{}, err
	}
	warmMs := time.Since(t1).Milliseconds()

	// Drop Linux page cache and measure cold sequential read + SHA-256.
	println("BENCH_STAGE: " + name + "_cold_read")
	_ = os.WriteFile("/proc/sys/vm/drop_caches", []byte("3\n"), 0o644)
	t2 := time.Now()
	coldDigest, err := sha256File(blobPath)
	if err != nil {
		return benchResult{}, err
	}
	coldMs := time.Since(t2).Milliseconds()
	if warmDigest != coldDigest {
		return benchResult{}, errors.New(name + ": warm vs cold digest mismatch")
	}

	// Measure 100 small-file create + write + read + unlink cycles.
	println("BENCH_STAGE: " + name + "_small_files")
	t3 := time.Now()
	smallPayload := bytes.Repeat([]byte("spacewave-s4fs-bench-"), 128)
	for i := range 100 {
		p := filepath.Join(mntDir, "small-"+strconv.Itoa(i)+".dat")
		if err := os.WriteFile(p, smallPayload, 0o644); err != nil {
			return benchResult{}, err
		}
		got, err := os.ReadFile(p)
		if err != nil {
			return benchResult{}, err
		}
		if !bytes.Equal(got, smallPayload) {
			return benchResult{}, errors.New(name + ": small file content mismatch")
		}
		if err := os.Remove(p); err != nil {
			return benchResult{}, err
		}
	}
	smallMs := time.Since(t3).Milliseconds()

	return benchResult{
		name:      name,
		writeMs:   writeMs,
		warmMs:    warmMs,
		coldMs:    coldMs,
		smallMs:   smallMs,
		digestHex: coldDigest,
	}, nil
}

// sha256File streams path and returns its hex-encoded SHA-256 digest.
func sha256File(path string) (string, error) {
	// Stream in 64 KiB reads so memory stays bounded.
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, make([]byte, 64*1024)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// printBenchLine writes a single benchmark summary line to stderr.
func printBenchLine(r benchResult) {
	// Emit structured key=value timings for easy comparison.
	println("FS_BENCH fs=" + r.name +
		" write_8m_ms=" + strconv.FormatInt(r.writeMs, 10) +
		" warm_read_8m_ms=" + strconv.FormatInt(r.warmMs, 10) +
		" cold_read_8m_ms=" + strconv.FormatInt(r.coldMs, 10) +
		" small_100_ms=" + strconv.FormatInt(r.smallMs, 10) +
		" digest=" + r.digestHex)
}
