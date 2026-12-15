//go:build !js

package kernel

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/osfs"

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
			var live uint64
			for b.Loop() {
				live = runBenchShell(b, dir, bb, bc.script)
			}
			b.ReportMetric(float64(live), "live-B")
		})
	}
}

// runBenchShell boots a kernel on a new runtime over the root at dir, runs
// script with sh -c and fails unless it prints ok. It returns the heap in use
// after the run, measured before the kernel and runtime close.
func runBenchShell(b *testing.B, dir string, bb []byte, script string) uint64 {
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rt := native.New(ctx)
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
