//go:build !js

package kernel

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/tetratelabs/wazero"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine/native"
)

// benchShellScripts are the shell workloads BenchmarkRootfsShell runs. Each
// boots a fresh kernel and BusyBox ash, so a sample includes boot, every
// vfork and exec, and teardown.
var benchShellScripts = []struct {
	name   string
	script string
}{
	// boot: ash starts, runs one builtin, and exits.
	{name: "boot", script: "echo ok"},
	// exec20 and exec200: external commands, each a vfork plus an exec of
	// basename, which is coreutils. Their difference is the cost of 180
	// execs of an already loaded binary.
	{name: "exec20", script: benchExecLoop(20)},
	{name: "exec200", script: benchExecLoop(200)},
	// pipeline: two exec'd stages joined by a pipe.
	{name: "pipeline", script: "seq 1 20000 | wc -l >/dev/null; echo ok"},
	// path20: 20 searches of PATH for a command it lacks, which miss in
	// every PATH directory.
	{name: "path20", script: "i=0; while [ $i -lt 20 ]; do nosuchcmd 2>/dev/null; i=$((i+1)); done; echo ok"},
	// lsl: a long listing of a large directory, which stats every entry.
	{name: "lsl", script: "ls -l /usr/bin >/dev/null; echo ok"},
}

// benchExecLoop returns a script that execs basename n times, then echoes ok.
func benchExecLoop(n int) string {
	return "i=0; while [ $i -lt " + strconv.Itoa(n) + " ]; do /usr/bin/basename /a/b >/dev/null; i=$((i+1)); done; echo ok"
}

// BenchmarkRootfsShell measures whole shell runs on the built root. The
// live-B metric is the heap in use after a garbage collection at the end of
// the last run, before the kernel and runtime close: what the run left
// retained. The host-calls and host-locked metrics count the root
// filesystem metadata calls of the last run, and those of them made while
// the kernel lock was held; on Spacewave's CDN root each costs a lookup
// through the block store, so a locked one stalls every process.
//
// Each workload runs twice: compiling every program (compile), and loading
// programs from a compile cache directory that an untimed run filled, opened
// anew for each sample as a new process would (disk-cache). The cache-B
// metric is the size of that directory's entries.
func BenchmarkRootfsShell(b *testing.B) {
	dir, err := filepath.Abs(filepath.Join("..", "rootfs", "out"))
	if err != nil {
		b.Fatal(err)
	}
	bb, err := os.ReadFile(filepath.Join(dir, "usr", "bin", "busybox"))
	if err != nil {
		b.Skipf("busybox not built: %v", err)
	}
	for _, bc := range benchShellScripts {
		b.Run(bc.name, func(b *testing.B) {
			b.Run("compile", func(b *testing.B) {
				var res benchShellResult
				for b.Loop() {
					res = runBenchShell(b, dir, bb, bc.script, "")
				}
				res.report(b)
			})
			b.Run("disk-cache", func(b *testing.B) {
				cacheDir := b.TempDir()
				runBenchShell(b, dir, bb, bc.script, cacheDir)
				var res benchShellResult
				for b.Loop() {
					res = runBenchShell(b, dir, bb, bc.script, cacheDir)
				}
				res.report(b)
				b.ReportMetric(float64(dirBytes(b, cacheDir)), "cache-B")
			})
		})
	}
}

// dirBytes returns the total size of the regular files under dir.
func dirBytes(b *testing.B, dir string) int64 {
	var n int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		n += fi.Size()
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	return n
}

// benchShellResult is what one shell run measured.
type benchShellResult struct {
	// live is the heap in use after the run.
	live uint64
	// calls and locked count the root filesystem metadata calls, and those
	// made with the kernel lock held.
	calls, locked int64
}

// report reports the result's metrics.
func (r benchShellResult) report(b *testing.B) {
	b.ReportMetric(float64(r.live), "live-B")
	b.ReportMetric(float64(r.calls), "host-calls")
	b.ReportMetric(float64(r.locked), "host-locked")
}

// countingFS counts the metadata calls made on a root filesystem, and those
// made while the kernel lock was held. A shell run is mostly one thread at a
// time, so a call whose TryLock fails is counted as made under the lock.
type countingFS struct {
	billy.Filesystem
	// k is the kernel whose lock the counts check.
	k atomic.Pointer[Kernel]
	// calls and locked are the counts.
	calls, locked atomic.Int64
}

// count counts one call.
func (c *countingFS) count() {
	c.calls.Add(1)
	k := c.k.Load()
	if k == nil {
		return
	}
	if k.mu.TryLock() {
		k.mu.Unlock()
		return
	}
	c.locked.Add(1)
}

// Lstat counts the call and stats the path.
func (c *countingFS) Lstat(p string) (os.FileInfo, error) {
	c.count()
	return c.Filesystem.Lstat(p)
}

// Stat counts the call and stats the path.
func (c *countingFS) Stat(p string) (os.FileInfo, error) {
	c.count()
	return c.Filesystem.Stat(p)
}

// ReadDir counts the call and lists the directory.
func (c *countingFS) ReadDir(p string) ([]fs.DirEntry, error) {
	c.count()
	return c.Filesystem.ReadDir(p)
}

// Readlink counts the call and reads the link.
func (c *countingFS) Readlink(p string) (string, error) {
	c.count()
	return c.Filesystem.Readlink(p)
}

// runBenchShell boots a kernel on a new runtime over the root at dir, runs
// script with sh -c and fails unless it prints ok. The runtime compiles
// through a new compile cache in cacheDir unless it is empty. It returns the
// heap in use after the run, measured before the kernel and runtime close,
// and the root filesystem calls the run made.
func runBenchShell(b *testing.B, dir string, bb []byte, script, cacheDir string) benchShellResult {
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var cache wazero.CompilationCache
	if cacheDir != "" {
		var err error
		if cache, err = wazero.NewCompilationCacheWithDir(cacheDir); err != nil {
			b.Fatal(err)
		}
		defer cache.Close(ctx)
	}
	rt := native.New(ctx, cache)
	host := &countingFS{Filesystem: osfs.New(dir)}
	defer rt.Close(ctx)
	k, err := New(ctx, rt, &Config{
		Stdout:        &stdout,
		Stderr:        &stderr,
		Stdin:         strings.NewReader(""),
		TerminalFD:    -1,
		RootFS:        host,
		RootFSPrivate: true,
		Env: map[string]string{
			"PATH": "/bin:/usr/bin:/sbin:/usr/sbin",
			"HOME": "/root",
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	defer k.Close(ctx)
	host.k.Store(k)
	if err := k.RunProcess(ctx, bb, "sh", "-c", script); err != nil {
		b.Fatalf("run: %v, stderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "ok") {
		b.Fatalf("stdout = %q, stderr: %s", stdout.String(), stderr.String())
	}
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	return benchShellResult{live: ms.HeapInuse, calls: host.calls.Load(), locked: host.locked.Load()}
}
