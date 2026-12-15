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
	"testing"
	"time"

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
}

// benchExecLoop returns a script that execs basename n times, then echoes ok.
func benchExecLoop(n int) string {
	return "i=0; while [ $i -lt " + strconv.Itoa(n) + " ]; do /usr/bin/basename /a/b >/dev/null; i=$((i+1)); done; echo ok"
}

// BenchmarkRootfsShell measures whole shell runs on the built root. The
// live-B metric is the heap in use after a garbage collection at the end of
// the last run, before the kernel and runtime close: what the run left
// retained.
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
				var live uint64
				for b.Loop() {
					live = runBenchShell(b, dir, bb, bc.script, "")
				}
				b.ReportMetric(float64(live), "live-B")
			})
			b.Run("disk-cache", func(b *testing.B) {
				cacheDir := b.TempDir()
				runBenchShell(b, dir, bb, bc.script, cacheDir)
				var live uint64
				for b.Loop() {
					live = runBenchShell(b, dir, bb, bc.script, cacheDir)
				}
				b.ReportMetric(float64(live), "live-B")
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

// runBenchShell boots a kernel on a new runtime over the root at dir, runs
// script with sh -c and fails unless it prints ok. The runtime compiles
// through a new compile cache in cacheDir unless it is empty. It returns the
// heap in use after the run, measured before the kernel and runtime close.
func runBenchShell(b *testing.B, dir string, bb []byte, script, cacheDir string) uint64 {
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
	defer rt.Close(ctx)
	k, err := New(ctx, rt, &Config{
		Stdout:     &stdout,
		Stderr:     &stderr,
		Stdin:      strings.NewReader(""),
		TerminalFD: -1,
		RootFS:     osfs.New(dir),
		Env: map[string]string{
			"PATH": "/bin:/usr/bin:/sbin:/usr/sbin",
			"HOME": "/root",
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	defer k.Close(ctx)
	if err := k.RunProcess(ctx, bb, "sh", "-c", script); err != nil {
		b.Fatalf("run: %v, stderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "ok") {
		b.Fatalf("stdout = %q, stderr: %s", stdout.String(), stderr.String())
	}
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	return ms.HeapInuse
}
