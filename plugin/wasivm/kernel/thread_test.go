//go:build !js || goscript

package kernel

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"
)

// threadsWasm is the guest of the thread tests, which testdata/build.sh
// builds from testdata/threads.c.
//
//go:embed testdata/threads.wasm
var threadsWasm []byte

// threadsPlainWasm is the thread guest without the Asyncify pass, whose
// calls the engine cannot suspend.
//
//go:embed testdata/threads-plain.wasm
var threadsPlainWasm []byte

// threadRun is the outcome of one scenario of the thread guest.
type threadRun struct {
	// stdout is what the guest printed and exit its exit code.
	stdout string
	exit   int
	// calls and switches are the kernel's counts of host calls run on
	// their own goroutine and of threads unwound for another.
	calls    uint64
	switches uint64
	// err is the error that ended the run when the guest did not exit.
	err error
}

// markWriter collects the guest's output and closes seen once the output
// holds mark.
type markWriter struct {
	mu   sync.Mutex
	out  bytes.Buffer
	mark string
	seen chan struct{}
	done bool
}

// Write adds p to the output.
func (w *markWriter) Write(p []byte) (int, error) {
	// Collect the output and look for the mark once.
	w.mu.Lock()
	defer w.mu.Unlock()
	w.out.Write(p)
	if !w.done && w.mark != "" && strings.Contains(w.out.String(), w.mark) {
		w.done = true
		close(w.seen)
	}
	return len(p), nil
}

// String returns the output so far.
func (w *markWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.String()
}

// runThreadGuest runs a scenario of the thread guest in a new kernel and
// checks that the run leaves no goroutine behind.
func runThreadGuest(t *testing.T, scenario string) threadRun {
	t.Helper()
	return runThreadGuestKilled(t, scenario, "")
}

// runThreadGuestKilled runs a scenario as runThreadGuest does and, unless
// mark is empty, kills the process once it printed mark.
func runThreadGuestKilled(t *testing.T, scenario, mark string) threadRun {
	t.Helper()
	return runThreadWasm(t, threadsWasm, scenario, mark)
}

// runThreadWasm runs a scenario of wasm, a build of the thread guest, as
// runThreadGuestKilled does. The guest finds itself at /bin/threads.
func runThreadWasm(t *testing.T, wasm []byte, scenario, mark string) threadRun {
	t.Helper()

	// Start a kernel on a runtime of its own, so closing both ends every
	// goroutine the run started.
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout(30*time.Second))
	defer cancel()
	rt := testRuntime(t, ctx)
	out := &markWriter{mark: mark, seen: make(chan struct{})}
	k, err := New(ctx, rt, &Config{Stdout: out, Stderr: out, Stdin: strings.NewReader(""), TerminalFD: -1})
	if err != nil {
		t.Fatal(err)
	}
	k.vfs.addFile("/bin/threads", wasm, 0o755)

	// Kill every process once the guest printed the mark.
	killed := make(chan struct{})
	go func() {
		defer close(killed)
		select {
		case <-ctx.Done():
			return
		case <-out.seen:
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		for _, p := range k.procs.filter(func(*Process) bool { return true }) {
			p.deliverSignal(SIGKILL)
		}
	}()

	// Run the scenario to its exit.
	run := threadRun{}
	err = k.RunProcess(ctx, wasm, "threads", scenario)
	var exitErr *ProcessExitError
	switch {
	case errors.As(err, &exitErr):
		run.exit = exitErr.Code
	case err != nil:
		run.err = err
	}
	run.stdout = out.String()
	run.calls, run.switches = k.threadCalls.Load(), k.threadSwitches.Load()

	// Close the kernel and the runtime, then count the goroutines again. An
	// exiting goroutine may need a few turns of the scheduler to be gone.
	if err := k.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-killed

	// Allow exiting goroutines a short window to finish unwinding.
	deadline := time.Now().Add(200 * time.Millisecond)
	after := runtime.NumGoroutine()
	for i := 0; after > before && (i < 1000 || time.Now().Before(deadline)); i++ {
		if i < 1000 {
			runtime.Gosched()
		} else {
			t := time.NewTimer(time.Millisecond) //gostyle:timer backoff
			<-t.C
		}
		after = runtime.NumGoroutine()
	}
	if after > before {
		buf := make([]byte, 1<<16)
		t.Fatalf("scenario %s leaked goroutines: %d before, %d after\n%s", scenario, before, after, buf[:runtime.Stack(buf, true)])
	}
	return run
}

// expect checks that the scenario exited with code and printed each line of
// want in order.
func (r threadRun) expect(t *testing.T, code int, want ...string) {
	t.Helper()

	// Check the exit code, which is 99 when the guest's own check failed.
	if r.err != nil {
		t.Fatalf("run failed: %v\n%s", r.err, r.stdout)
	}
	if r.exit != code {
		t.Fatalf("exit code %d, want %d\n%s", r.exit, code, r.stdout)
	}

	// Find the lines in order.
	rest := r.stdout
	for _, line := range want {
		_, after, ok := strings.Cut("\n"+rest, "\n"+line+"\n")
		if !ok {
			t.Fatalf("output lacks line %q, or has it out of order\n%s", line, r.stdout)
		}
		rest = after
	}
	if strings.Contains(r.stdout, "FAIL") {
		t.Fatalf("guest check failed\n%s", r.stdout)
	}
}

// TestThreadJoin checks that threads run in turn on stacks of their own and
// that join returns each thread's result, whether it returned or exited.
func TestThreadJoin(t *testing.T) {
	// The trace shows the three threads taking turns at each yield.
	run := runThreadGuest(t, "join")
	run.expect(t, 0,
		"r0=7", "r1=17", "r2=222", "trace=abcabcabc",
		"join_self=-16", "join_gone=-71", "detach=0", "join_detached=-28", "detach_twice=-28",
		"grown=0", "own_stack=5", "done",
	)
	if run.switches == 0 {
		t.Fatal("no thread unwound for another")
	}
}

// TestThreadBlockingRead checks that a thread blocked reading a pipe lets
// the thread that writes it run.
func TestThreadBlockingRead(t *testing.T) {
	run := runThreadGuest(t, "read")
	run.expect(t, 0, "writing", "read:hello", "n=5", "done")
	if run.switches == 0 {
		t.Fatal("the blocked reader did not unwind for the writer")
	}
}

// TestThreadBlockingPoll checks that a thread blocked in poll lets another
// thread sleep and then make its descriptor ready.
func TestThreadBlockingPoll(t *testing.T) {
	run := runThreadGuest(t, "poll")
	run.expect(t, 0, "writing", "ready=1", "joined=1", "done")
}

// TestThreadFutex checks a futex lock under contention and futex condition
// variables between producers and consumers, and the results of a wait that
// does not block or that times out.
func TestThreadFutex(t *testing.T) {
	// Two producers each queue 1 to 50, one of them offset by 1000.
	sum := 2*(50*51/2) + 50*1000
	run := runThreadGuest(t, "futex")
	run.expect(t, 0,
		"sum="+itoa(sum), "contended=1",
		"mismatch=-6", "timeout=-73", "wake_none=0", "done",
	)
}

// TestThreadManyBlocked checks that threads blocked at once on pipes, futex
// words and clocks each wake for their own event, with no wakeup lost and
// without spinning while all of them wait.
func TestThreadManyBlocked(t *testing.T) {
	// Each reader returns its letter, each futex waiter its word and each
	// sleeper 1.
	sum := 6
	for i := range 6 {
		sum += 'A' + i + i + 1
	}
	run := runThreadGuest(t, "many")
	run.expect(t, 0, "arrived=18", "woken=18", "sum="+itoa(sum), "done")

	// Each blocking call hands the baton back a bounded number of times. A
	// scheduler that spun while the threads waited would make far more.
	if run.calls > 2000 {
		t.Fatalf("%d host calls for a few dozen blocking calls", run.calls)
	}
}

// TestThreadProcessExit checks that the process ends at once, with no
// goroutine left, while other threads run or block in a read, a futex wait
// and a sleep: when the first thread exits or returns, when another thread
// exits the process, and when the last thread ends after the first.
func TestThreadProcessExit(t *testing.T) {
	// Each scenario leaves four threads behind: three blocked, one running.
	t.Run("exit", func(t *testing.T) {
		runThreadGuest(t, "exit").expect(t, 7, "exiting")
	})
	t.Run("exitFromThread", func(t *testing.T) {
		runThreadGuest(t, "exit-thread").expect(t, 9, "thread exits")
	})
	t.Run("mainReturns", func(t *testing.T) {
		runThreadGuest(t, "return").expect(t, 0, "returning")
	})
	t.Run("mainThreadExits", func(t *testing.T) {
		runThreadGuest(t, "main-exit").expect(t, 0, "main thread exits", "last thread")
	})
}

// TestThreadKill checks that SIGKILL ends a process whose threads all block,
// with no goroutine left.
func TestThreadKill(t *testing.T) {
	runThreadGuestKilled(t, "hang", "blocked\n").expect(t, 128+SIGKILL, "blocked")
}

// TestThreadFork checks that a fork from a thread that is not the first
// copies that thread alone: the child runs it as its first thread and exits,
// and the parent's other threads carry on.
func TestThreadFork(t *testing.T) {
	// The bystander blocks across the fork and wakes once, in the parent.
	run := runThreadGuest(t, "fork")
	run.expect(t, 0, "child", "status=42", "forker=5", "bystander="+itoa('k'), "side_effect=1", "done")
}

// TestThreadSingle checks that a process with one thread makes its blocking
// calls in place: no call runs on a goroutine of its own and nothing unwinds.
func TestThreadSingle(t *testing.T) {
	run := runThreadGuest(t, "single")
	run.expect(t, 0, "n=4", "solo", "timeout=-73", "self=1", "join_self=-16", "done")
	if run.calls != 0 || run.switches != 0 {
		t.Fatalf("a lone thread made %d host calls on their own goroutine and unwound %d times", run.calls, run.switches)
	}
}

// TestThreadInPlace checks that a blocked thread whose own wait ends first
// continues without unwinding, although another thread exists.
func TestThreadInPlace(t *testing.T) {
	// The first thread unwinds once to start the reader, which unwinds once
	// when the first thread's sleep ends. The other sleeps end in place.
	run := runThreadGuest(t, "inplace")
	run.expect(t, 0, "inplace done")
	if run.switches > 3 {
		t.Fatalf("%d switches for sleeps that end with no other thread ready", run.switches)
	}
}

// TestThreadExec checks that an exec from a thread that is not the first
// replaces the program while the other threads run or block in a read, a
// futex wait and a sleep: their host calls end before the instance closes,
// and the replacement runs as the process's only thread.
func TestThreadExec(t *testing.T) {
	// Repeat the run, since the calls of the blocked threads end in an
	// order the scheduler chooses.
	for range 5 {
		runThreadGuest(t, "exec").expect(t, 0, "exec", "replaced", "done")
	}
}

// TestThreadExecDefers checks that exec only records the program and ends
// the calling thread's process: it leaves the descriptors, the instance and
// the start of the program to the engine goroutine, which first waits for the
// host calls of the other threads.
func TestThreadExecDefers(t *testing.T) {
	// Give a process without an instance a program to run. An exec that
	// touched the instance would fail on it.
	ctx := t.Context()
	rt := testRuntime(t, ctx)
	k, err := New(ctx, rt, &Config{Stdin: strings.NewReader(""), TerminalFD: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close(ctx)

	// Make the program's file and the process that execs it.
	k.vfs.addFile("/bin/threads", threadsWasm, 0o755)
	p := newProcess(k, 7, []string{"old"})
	fds := len(p.fds)

	// Exec the program under the kernel lock, as a host call does.
	var ended any
	func() {
		// Catch the panic that ends the process.
		defer func() { ended = recover() }()
		k.mu.Lock()
		defer k.mu.Unlock()
		p.exec(ctx, "/bin/threads", []string{"threads", "exec-done"}, nil)
	}()
	if _, ok := ended.(*ProcessExitError); !ok {
		t.Fatalf("exec ended with %v, want a process exit", ended)
	}

	// The process holds the program and is otherwise as it was.
	e := p.pendingExec
	if e == nil || e.resolved != "/bin/threads" || len(e.args) != 2 {
		t.Fatalf("pending exec %+v", e)
	}
	if p.selfExecProc != nil || len(p.fds) != fds || p.args[0] != "old" {
		t.Fatalf("exec replaced the process before its guest was over: %d descriptors, args %v", len(p.fds), p.args)
	}

	// A guest that did not end for the exec drops the program.
	if child := p.finishExec(ctx, false); child != nil || p.pendingExec != nil {
		t.Fatalf("finish of an exec that did not end the guest = %v, pending %v", child, p.pendingExec)
	}
}

// TestThreadReadyQueue checks the queue of ready threads: it hands them out
// in arrival order, keeps no reference to a thread it handed out, and hands
// none out once the process's context ended.
func TestThreadReadyQueue(t *testing.T) {
	// Queue more threads than one compaction covers.
	ts := newThreads(newProcess(&Kernel{}, 1, nil))
	queued := make([]*thread, 9)
	for i := range queued {
		queued[i] = &thread{set: ts, tid: 100 + i}
		ts.queue(queued[i])
	}

	// Take them in order. No slot of the queue's storage that is not a
	// waiting thread may still point at one.
	for i, want := range queued {
		if got := ts.pick(t.Context()); got != want {
			t.Fatalf("pick %d = %v, want thread %d", i, got, want.tid)
		}
		ts.mu.Lock()
		storage, waiting := ts.ready[:cap(ts.ready)], ts.ready[ts.head:]
		ts.mu.Unlock()
		for j, slot := range storage {
			if slot != nil && !slices.Contains(waiting, slot) {
				t.Fatalf("after pick %d, slot %d still holds thread %d", i, j, slot.tid)
			}
			if slot != nil && slices.Index(queued, slot) <= i {
				t.Fatalf("after pick %d, slot %d holds thread %d, which was handed out", i, j, slot.tid)
			}
		}
	}

	// A killed process hands out none, although one is ready.
	ctx, cancel := context.WithCancel(t.Context())
	ts.queue(queued[0])
	cancel()
	if got := ts.pick(ctx); got != nil {
		t.Fatalf("pick of a killed process = thread %d", got.tid)
	}
}

// TestThreadErrno checks that a failed POSIX call sets errno through a
// guest __errno_location that calls back into the kernel, for a lone thread
// and for threads whose calls fail at once or after blocking, and that each
// thread finds its own errno.
func TestThreadErrno(t *testing.T) {
	// EBADF is 8, ENOENT 44 and EAGAIN 6 in the guest's numbering.
	run := runThreadGuest(t, "errno")
	run.expect(t, 0, "lone=8", "blocked0=6", "blocked1=6", "main=0", "after=44", "done")
}

// TestThreadTLS checks that each thread keeps its thread-local storage base
// across switches, whether it inherited the base or was created with one,
// and that a fork child has the base of the thread that forked.
func TestThreadTLS(t *testing.T) {
	run := runThreadGuest(t, "tls")
	run.expect(t, 0, "child=42", "own=333", "main=111", "done")
}

// TestThreadErrors checks the errors of join, detach and the futex calls: a
// second join or a detach of a thread being joined, a join with a bad result
// pointer, which leaves the thread joinable, a detach after the exit, and a
// futex word that is unaligned or outside the memory.
func TestThreadErrors(t *testing.T) {
	// EINVAL is 28, ESRCH 71 and EFAULT 21 in the guest's numbering.
	run := runThreadGuest(t, "errors")
	run.expect(t, 0,
		"join_twice=-28", "detach_joining=-28", "joined_first=61", "join_collected=-71",
		"join_fault=-21", "join_again=8",
		"detach_exited=0", "join_released=-71",
		"wait_unaligned=-28", "wake_unaligned=-28", "wait_fault=-21", "done",
	)
}

// TestThreadSignal checks that a caught signal interrupts one blocked thread
// that does not block it, which runs the handler and leaves no futex waiter
// behind, while the thread that blocks the signal and the second thread that
// does not keep waiting, each with its own mask.
func TestThreadSignal(t *testing.T) {
	// EINTR is 27 in the guest's numbering.
	run := runThreadGuest(t, "signal")
	run.expect(t, 0,
		"handled_here=0", "interrupted=-27", "handled=1", "by_waiter=1", "wake_interrupted=0",
		"wake=1", "woken=0", "wake=1", "woken=0",
		"handled_once=1", "blocked_here=1", "done",
	)
}

// TestThreadUnsupported checks a guest the kernel cannot switch threads in:
// one without the Asyncify pass, and one whose stack pointer and thread-local
// storage base the kernel cannot find. Creating a thread fails, with EINVAL
// for a thread-local storage base the guest has no global for, and the exit
// of the only thread ends the process as a return from main does.
func TestThreadUnsupported(t *testing.T) {
	// EAGAIN is 6 and EINVAL 28 in the guest's numbering.
	t.Run("noAsyncify", func(t *testing.T) {
		// An engine that suspends the guest at every host call runs none
		// of such a guest.
		run := runThreadWasm(t, threadsPlainWasm, "plain", "")
		if hostCallsSuspend {
			if run.err == nil || !strings.Contains(run.err.Error(), "asyncify") {
				t.Fatalf("a guest without Asyncify ran: exit %d, %v\n%s", run.exit, run.err, run.stdout)
			}
			return
		}

		// Any other engine runs it as one thread.
		run.expect(t, 0, "create=-6", "create_tls=-6", "exiting")
	})
	t.Run("noGlobals", func(t *testing.T) {
		run := runThreadWasm(t, stripWasmNames(t, threadsWasm), "plain", "")
		run.expect(t, 0, "create=-6", "create_tls=-28", "exiting")
	})
}

// stripWasmNames returns wasm without its name section, which is where the
// kernel finds the globals of a guest.
func stripWasmNames(t *testing.T, wasm []byte) []byte {
	t.Helper()

	// Copy each section but the custom section called name.
	out := bytes.Clone(wasm[:8])
	for rest := wasm[8:]; len(rest) != 0; {
		// Read the section's id and size.
		size, n := binary.Uvarint(rest[1:])
		if n <= 0 || uint64(len(rest)-1-n) < size {
			t.Fatal("malformed wasm section")
		}
		section := rest[:1+n+int(size)]
		rest = rest[len(section):]

		// Keep it unless it is the name section.
		if section[0] == 0 && bytes.HasPrefix(section[1+n:], []byte("\x04name")) {
			continue
		}
		out = append(out, section...)
	}
	return out
}

// itoa formats n in decimal.
func itoa(n int) string {
	return strconv.Itoa(n)
}
