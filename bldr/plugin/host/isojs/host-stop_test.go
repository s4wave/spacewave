//go:build !goscript

package plugin_host_isojs_test

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/core"
	starpc_mock "github.com/aperturerobotics/starpc/mock"
	"github.com/aperturerobotics/starpc/srpc"
	plugin_host_isojs "github.com/s4wave/spacewave/bldr/plugin/host/isojs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/sirupsen/logrus"
)

// hostProducerPattern matches goroutines a plugin invocation starts: the host
// itself, the RPC server and handlers, and the transport.
var hostProducerPattern = regexp.MustCompile(`bldr/plugin/host/isojs\.|starpc/srpc\.|starpc/mock\.|libp2p/go-yamux`)

// transportTails match transport goroutines that their owners do not join and
// that cannot deliver once ExecutePlugin closed the transport: the ones a yamux
// session starts, which Session.Close stops without waiting for their return,
// and RwcConn's rxPump, which returns its read error into a packet channel
// nobody reads. They may run at the return but must exit.
var transportTails = []string{
	"created by github.com/libp2p/go-yamux/v5.newSession",
	"created by github.com/aperturerobotics/starpc/srpc.NewRwcConn",
}

// isTransportTail reports whether stack is one of transportTails.
func isTransportTail(stack string) bool {
	for _, tail := range transportTails {
		if strings.Contains(stack, tail) {
			return true
		}
	}
	return false
}

// hostProducers counts live goroutines whose stacks match hostProducerPattern,
// with transport tails counted apart, and returns the producer stacks.
func hostProducers() (producers, tails int, stacks string) {
	// Dump every goroutine stack.
	var buf bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&buf, 2)

	// Keep the stacks that belong to a plugin invocation.
	var matched strings.Builder
	for stack := range strings.SplitSeq(buf.String(), "\n\n") {
		switch {
		case !hostProducerPattern.MatchString(stack):
		case isTransportTail(stack):
			tails++
		default:
			producers++
			matched.WriteString(stack)
			matched.WriteString("\n\n")
		}
	}
	return producers, tails, matched.String()
}

// stopRun is the outcome of one ExecutePlugin call.
type stopRun struct {
	// err is the terminal result, valid when returned is set.
	err error
	// returned reports whether ExecutePlugin returned within the bound.
	returned bool
	// elapsed is the time from cancel (or start, without cancel) to return.
	elapsed time.Duration
	// returnedAt is when ExecutePlugin returned.
	returnedAt time.Time
	// survivors counts invocation goroutines alive right after the return.
	survivors int
	// tails counts transport tails alive right after the return.
	tails int
	// lingering counts transport tails still alive 200ms after the return.
	lingering int
	// stacks holds the surviving goroutine stacks.
	stacks string
}

// runHostPlugin runs script with an empty host mux. See runHostPluginMux.
func runHostPlugin(t *testing.T, script string, cancelAfter, bound time.Duration) stopRun {
	return runHostPluginMux(t, script, srpc.NewMux(), nil, cancelAfter, bound)
}

// runHostPluginMux runs script as a plugin entrypoint through IsoJsHost.ExecutePlugin.
// When cancelAfter is positive the run context is canceled after it. The call
// may take bound to return.
// When ready is set, cancelAfter counts from its close instead of the start,
// and the plugin has the whole run to reach it.
func runHostPluginMux(t *testing.T, script string, mux srpc.Mux, ready <-chan struct{}, cancelAfter, bound time.Duration) stopRun {
	t.Helper()

	// Start a bus and an IsoJS host with the default heap cap.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	host := plugin_host_isojs.NewIsoJsHost(b, le, 0)

	// Serve the entrypoint from an in-memory dist tree.
	cursor, err := unixfs_iofs.NewFSCursor(fstest.MapFS{"p.js": {Data: []byte(script)}})
	if err != nil {
		t.Fatal(err)
	}
	dist, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer dist.Release()

	// Run the plugin, canceling it after cancelAfter when asked.
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		done <- host.ExecutePlugin(runCtx, "stop-test", "", "", "root", "p.js", dist, nil, mux, func(srpc.Client) error { return nil })
	}()
	if ready != nil {
		select {
		case <-ready:
		case err := <-done:
			t.Fatalf("plugin returned before ready: %v", err)
		case <-ctx.Done():
			t.Fatal("plugin never became ready")
		}
	}
	if cancelAfter > 0 {
		time.Sleep(cancelAfter)
		started = time.Now()
		runCancel()
	}

	// Wait for the terminal result and count what outlived it.
	select {
	case err := <-done:
		run := stopRun{err: err, returned: true, elapsed: time.Since(started), returnedAt: time.Now()}
		run.survivors, run.tails, run.stacks = hostProducers()
		time.Sleep(200 * time.Millisecond)
		_, run.lingering, _ = hostProducers()
		if run.lingering != 0 {
			t.Errorf("%d transport tails still run 200ms after the return", run.lingering)
		}
		return run
	case <-time.After(bound):
		run := stopRun{elapsed: bound}
		run.survivors, _, run.stacks = hostProducers()
		return run
	}
}

// TestIsoJsHostStop stops plugin invocations at each exit: a failed import, a
// normal exit, a failing exit, cancellation while serving timers, and
// cancellation while the plugin is blocked writing to a peer that stopped
// reading. Each must return once with the initiating result and leave no
// producer behind. Sizes 1 and 64 vary the active timer sources.
func TestIsoJsHostStop(t *testing.T) {
	// A failed import reports the import error from stderr.
	t.Run("failed import", func(t *testing.T) {
		// Run a script whose top level throws.
		run := runHostPlugin(t, "throw new Error('boom-import')", 0, 10*time.Second)
		t.Logf("returned=%v elapsed=%v survivors=%d err=%v", run.returned, run.elapsed, run.survivors, run.err)
		if !run.returned || run.err == nil || !strings.Contains(run.err.Error(), "boom-import") {
			t.Fatalf("failed import result = %v (returned %v)", run.err, run.returned)
		}
		if run.survivors != 0 {
			t.Fatalf("%d producers survived:\n%s", run.survivors, run.stacks)
		}
	})

	// A normal exit and a failing exit keep their own result on every run.
	for _, code := range []int{0, 3} {
		t.Run("exit "+strconv.Itoa(code), func(t *testing.T) {
			// Run the exit twenty times and count wrong results.
			var wrong, survived, tails int
			for range 20 {
				run := runHostPlugin(t, "globalThis.std.exit("+strconv.Itoa(code)+")", 0, 10*time.Second)
				if !run.returned {
					t.Fatal("exit did not return")
				}
				want := code == 0 && run.err == nil || code != 0 && run.err != nil && strings.Contains(run.err.Error(), "plugin exited with code "+strconv.Itoa(code))
				if !want {
					wrong++
					t.Logf("exit %d returned %v", code, run.err)
				}
				if run.survivors != 0 && survived == 0 {
					t.Logf("survivors:\n%s", run.stacks)
				}
				survived += run.survivors
				tails += run.tails
			}
			t.Logf("exit %d: %d of 20 wrong results, %d surviving producers, %d transport tails at return", code, wrong, survived, tails)
			if wrong != 0 || survived != 0 {
				t.Fatalf("exit %d: %d wrong results, %d surviving producers", code, wrong, survived)
			}
		})
	}

	// Cancellation stops n timer sources while a host RPC handler is blocked.
	blockedRPC := bundleFixture(t, "host-stop_test.ts", nil)
	for _, n := range []int{1, 64} {
		t.Run("blocked rpc "+strconv.Itoa(n), func(t *testing.T) {
			// Register a mock whose blocked call waits for its context and
			// takes 50ms to unwind.
			var handlers atomic.Int32
			var blockedDone atomic.Pointer[time.Time]
			ticked := make(chan struct{})
			var tickedOnce sync.Once
			mux := srpc.NewMux()
			mock := &starpc_mock.MockServer{MockRequestCb: func(ctx context.Context, msg *starpc_mock.MockMsg) (*starpc_mock.MockMsg, error) {
				// Answer the timer report; hold the blocked call.
				if msg.GetBody() == "ticked" {
					tickedOnce.Do(func() { close(ticked) })
					return &starpc_mock.MockMsg{Body: "ok"}, nil
				}
				handlers.Add(1)
				<-ctx.Done()
				time.Sleep(50 * time.Millisecond)
				now := time.Now()
				blockedDone.Store(&now)
				return nil, ctx.Err()
			}}
			if err := mock.Register(mux); err != nil {
				t.Fatal(err)
			}

			// Cancel once timers delivered while the call was blocked.
			script := strings.ReplaceAll(blockedRPC, "TIMERS", strconv.Itoa(n))
			run := runHostPluginMux(t, script, mux, ticked, time.Millisecond, 5*time.Second)
			done := blockedDone.Load()
			finishedFirst := done != nil && !done.After(run.returnedAt)
			t.Logf("returned=%v elapsed=%v survivors=%d blocked handlers=%d handler finished before return=%v err=%v", run.returned, run.elapsed, run.survivors, handlers.Load(), finishedFirst, run.err)
			if !run.returned {
				t.Fatalf("ExecutePlugin did not return within 5s of cancel; %d producers:\n%s", run.survivors, run.stacks)
			}
			if handlers.Load() != 1 || !finishedFirst {
				t.Fatalf("blocked handler outlived the invocation (entered %d)", handlers.Load())
			}
			if run.survivors != 0 {
				t.Fatalf("%d producers survived:\n%s", run.survivors, run.stacks)
			}
		})
	}

	// Cancellation stops a plugin while it writes large frames to /dev/out.
	flood := bundleFixture(t, "host-stop-flood_test.ts", nil)
	t.Run("cancel during write", func(t *testing.T) {
		// Run ten floods, canceling each mid-stream.
		var hung, survived int
		for i := range 10 {
			mux := srpc.NewMux()
			calls := make(chan struct{}, 1)
			mock := &starpc_mock.MockServer{MockRequestCb: func(context.Context, *starpc_mock.MockMsg) (*starpc_mock.MockMsg, error) {
				select {
				case calls <- struct{}{}:
				default:
				}
				return &starpc_mock.MockMsg{Body: "ok"}, nil
			}}
			if err := mock.Register(mux); err != nil {
				t.Fatal(err)
			}
			run := runHostPluginMux(t, flood, mux, calls, time.Duration(i+1)*7*time.Millisecond, 3*time.Second)
			t.Logf("run %d: returned=%v elapsed=%v survivors=%d err=%v", i, run.returned, run.elapsed, run.survivors, run.err)
			if !run.returned {
				hung++
				if hung == 1 {
					t.Logf("hung stacks:\n%s", run.stacks)
				}
			}
			survived += run.survivors
		}
		if hung != 0 || survived != 0 {
			t.Fatalf("%d of 10 runs hung after cancel, %d surviving producers", hung, survived)
		}
	})

	// Cancellation stops a timer callback writing yamux pings in a tight loop.
	pings := `globalThis.os.setTimeout(() => {
  const fd = globalThis.os.open('/dev/out', 1)
  const ping = new Uint8Array([0, 2, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1])
  for (;;) globalThis.os.write(fd, ping.buffer, 0, ping.length)
}, 1)
export default async function main() { await new Promise(() => {}) }`
	t.Run("cancel during ping writes", func(t *testing.T) {
		// Cancel ten ping writers at staggered times.
		var hung int
		for i := range 10 {
			run := runHostPlugin(t, pings, time.Duration(i+1)*7*time.Millisecond, 3*time.Second)
			t.Logf("run %d: returned=%v elapsed=%v survivors=%d err=%v", i, run.returned, run.elapsed, run.survivors, run.err)
			if !run.returned {
				hung++
				if hung == 1 {
					t.Logf("hung stacks:\n%s", run.stacks)
				}
			}
		}
		if hung != 0 {
			t.Fatalf("%d of 10 runs hung after cancel", hung)
		}
	})

	// Cancellation stops n idle timer sources; garbage on /dev/out from n
	// timers ends the run by itself with the transport's protocol error.
	for _, n := range []int{1, 64} {
		serving := `for (let i = 0; i < N; i++) globalThis.os.setInterval(() => { globalThis.ticks = (globalThis.ticks || 0) + 1 }, 1)
export default async function main() { await new Promise(() => {}) }`
		garbage := `const fd = globalThis.os.open('/dev/out', 1); const junk = new Uint8Array(64 * 1024).fill(0xff);
for (let i = 0; i < N; i++) globalThis.os.setInterval(() => { globalThis.os.write(fd, junk.buffer, 0, junk.length) }, 1)
export default async function main() { await new Promise(() => {}) }`
		for _, c := range []struct {
			name, script string
			cancelAfter  time.Duration
		}{{"serving timers", serving, 200 * time.Millisecond}, {"garbage output", garbage, 0}} {
			t.Run(c.name+" "+strconv.Itoa(n), func(t *testing.T) {
				// Cancel the serving timers once they run; garbage stops the
				// run without a cancel.
				run := runHostPlugin(t, strings.ReplaceAll(c.script, "N", strconv.Itoa(n)), c.cancelAfter, 5*time.Second)
				t.Logf("returned=%v elapsed=%v survivors=%d err=%v", run.returned, run.elapsed, run.survivors, run.err)
				if c.name == "garbage output" && (run.err == nil || !strings.Contains(run.err.Error(), "invalid protocol version")) {
					t.Fatalf("garbage output result = %v", run.err)
				}
				if !run.returned {
					t.Fatalf("ExecutePlugin did not return within 5s; %d producers:\n%s", run.survivors, run.stacks)
				}
				if run.survivors != 0 {
					t.Fatalf("%d producers survived:\n%s", run.survivors, run.stacks)
				}
			})
		}
	}

	// Cancellation stops compiling a large module promptly without leaving
	// host producers behind.
	t.Run("cancel during compile", func(t *testing.T) { cancelDuringCompile(t, false) })
	t.Run("cancel during timer import", func(t *testing.T) { cancelDuringCompile(t, true) })
}

// cancelDuringCompile cancels a plugin as it imports its entry or a timer dependency.
func cancelDuringCompile(t *testing.T, postBoot bool) {
	// Build a module large enough to observe the compiler in flight.
	var b strings.Builder
	const stmt = "(() => { const a = [1, 2, 3]; return a.map((x) => x * 2); })();\n"
	b.Grow(len(stmt) * 200000)
	for range 200000 {
		b.WriteString(stmt)
	}
	b.WriteString("export default async function main() {}\n")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	cb, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	host := plugin_host_isojs.NewIsoJsHost(cb, le, 0)

	// The timer cannot fire until the boot import has returned.
	files := fstest.MapFS{"p.js": {Data: []byte(b.String())}}
	if postBoot {
		files["large.js"] = files["p.js"]
		files["p.js"] = &fstest.MapFile{Data: []byte(`globalThis.os.setTimeout(() => import('/dist/large.js'), 1)
export default async function main() { await new Promise(() => {}) }`)}
	}
	cursor, err := unixfs_iofs.NewFSCursor(files)
	if err != nil {
		t.Fatal(err)
	}
	dist, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer dist.Release()

	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	done := make(chan error, 1)
	go func() {
		done <- host.ExecutePlugin(runCtx, "stop-test", "", "", "root", "p.js", dist, nil, srpc.NewMux(), func(srpc.Client) error { return nil })
	}()

	// Match both frames in the same goroutine, in the expected host phase.
	deadline := time.Now().Add(30 * time.Second)
waitCompile:
	for {
		var stacks bytes.Buffer
		if err := pprof.Lookup("goroutine").WriteTo(&stacks, 2); err != nil {
			t.Fatal(err)
		}
		for stack := range strings.SplitSeq(stacks.String(), "\n\n") {
			if strings.Contains(stack, "isojs/compiler.CompileContext") && strings.Contains(stack, "newModuleImportHook") && strings.Contains(stack, ".runEventLoop(") == postBoot {
				break waitCompile
			}
		}
		select {
		case err := <-done:
			t.Fatalf("ExecutePlugin returned before compiling the target module: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("ExecutePlugin never entered isojs/compiler.CompileContext")
		}
		time.Sleep(2 * time.Millisecond)
	}

	started := time.Now()
	runCancel()
	select {
	case err := <-done:
		elapsed := time.Since(started)
		survivors, _, s := hostProducers()
		t.Logf("returned=true elapsed=%v survivors=%d err=%v", elapsed, survivors, err)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel during compile result = %v, want context.Canceled", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("cancel during compile returned %v after cancel, want <= 2s", elapsed)
		}
		if survivors != 0 {
			t.Fatalf("%d producers survived:\n%s", survivors, s)
		}
		time.Sleep(200 * time.Millisecond)
		if _, lingering, _ := hostProducers(); lingering != 0 {
			t.Fatalf("%d transport tails still run 200ms after the return", lingering)
		}
	case <-time.After(5 * time.Second):
		survivors, _, s := hostProducers()
		t.Fatalf("ExecutePlugin did not return within 5s of cancel; %d producers:\n%s", survivors, s)
	}
}
