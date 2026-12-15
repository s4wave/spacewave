//go:build !js

package kernel

import (
	"bytes"
	"context"
	_ "embed"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine/native"
)

// threadsWasm is the guest of the thread tests, which testdata/build.sh
// builds from testdata/threads.c.
//
//go:embed testdata/threads.wasm
var threadsWasm []byte

// threadRun is the outcome of one scenario of the thread guest.
type threadRun struct {
	// stdout is what the guest printed and exit its exit code.
	stdout string
	exit   int
	// calls and switches are the kernel's counts of host calls run on
	// their own goroutine and of threads unwound for another.
	calls    uint64
	switches uint64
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

	// Start a kernel on a runtime of its own, so closing both ends every
	// goroutine the run started.
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout(30*time.Second))
	defer cancel()
	rt := native.New(ctx)
	out := &markWriter{mark: mark, seen: make(chan struct{})}
	k, err := New(ctx, rt, &Config{Stdout: out, Stderr: out, Stdin: strings.NewReader(""), TerminalFD: -1})
	if err != nil {
		t.Fatal(err)
	}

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
	err = k.RunProcess(ctx, threadsWasm, "threads", scenario)
	var exitErr *ProcessExitError
	switch {
	case errors.As(err, &exitErr):
		run.exit = exitErr.Code
	case err != nil:
		t.Fatalf("scenario %s: %v\n%s", scenario, err, out.String())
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
	after := runtime.NumGoroutine()
	for range 1000 {
		if after <= before {
			break
		}
		runtime.Gosched()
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
	// Six sleepers wake during the first sleep. Each reader returns its
	// letter, each futex waiter its word and each sleeper 1.
	sum := 6
	for i := range 6 {
		sum += 'A' + i + i + 1
	}
	run := runThreadGuest(t, "many")
	run.expect(t, 0, "slept=6", "woken=18", "sum="+itoa(sum), "done")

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

// itoa formats n in decimal.
func itoa(n int) string {
	return strconv.Itoa(n)
}
