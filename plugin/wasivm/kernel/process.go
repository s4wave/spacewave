package kernel

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine"
)

// Process is a running guest program. Its syscall methods run on the
// program's goroutine and reach the shared kernel state through kernel.
type Process struct {
	procState
	sigState

	kernel *Kernel
	inst   engine.Instance
	// module holds the compiled program inst runs, from its start until inst
	// closes. A fork instantiates it again and copies inst's memory and the
	// module's mutable globals into the new instance.
	module *moduleRef
	// cancel ends the program. Exit and a terminating signal call it.
	cancel context.CancelFunc
	// started is when the process started, kept across exec.
	started time.Time
	// memSize is the size of the program's memory at its last host call. The
	// kernel lock guards it.
	memSize uint32
	// mappings holds the program's writable shared file mappings. The kernel
	// lock guards it.
	mappings []*mapping

	// exitCh closes when the program has exited and exitCode and exitSignal
	// are final. exitSignal is the signal that ended the program, or 0.
	exitCh     chan struct{}
	exitCode   int
	exitSignal uint32

	// selfExecProc is the process that replaced this one through exec. The
	// caller waits on the replacement. selfExecProc is set under sigMu, and
	// subsequent signals are forwarded to the replacement.
	selfExecProc *Process
	// pendingExec is the program an exec recorded, which replaces the
	// process once its guest is over.
	pendingExec *pendingExec
	// pendingErrno is the WASI errno the running host call failed with, or
	// 0. The kernel lock guards it.
	pendingErrno uint32
	// jmpBufs holds the states setjmp recorded.
	jmpBufs jmpTable
	// realTimer is ITIMER_REAL, or nil until the program first arms it.
	realTimer *intervalTimer
	// handlerDepth counts the signal handlers running.
	handlerDepth int
	// threads holds the program's threads, from its start.
	threads *threads
	// futexes holds the threads waiting on each futex word by its address.
	// The kernel lock guards it.
	futexes map[uint32][]*futexWaiter

	// sigMu guards sigState and the signal fields below.
	sigMu sync.Mutex
	// sigTerm is the terminating signal the process received. The process
	// is canceled, at once or when it starts.
	sigTerm uint32
	// sigInterrupts end the blocking calls in progress, one for each thread
	// that blocks, so that a caught signal's handler runs promptly.
	sigInterrupts []*sigInterrupt
	// sigWaitCh closes on every delivery to wake rt_sigtimedwait and
	// rt_sigsuspend. It is created again on demand after a wake.
	sigWaitCh chan struct{}
	// sigUnblockedDeliveries counts deliveries that took their disposition
	// rather than staying pending, so rt_sigsuspend can tell a wake that
	// ran a handler from a signal held by the mask.
	sigUnblockedDeliveries uint64
}

// procState is the state a fork child copies from its parent.
type procState struct {
	pid  int
	ppid int
	pgid int
	sid  int
	// ctty is the process's pty when one is its controlling terminal. Nil
	// leaves the console as its controlling terminal.
	ctty *tty

	// The credentials: the user and group ids and the supplementary groups.
	// Every process runs as root by default, and the kernel stores the ids
	// without checking file permissions.
	uids   ids
	gids   ids
	groups []uint32

	// fds maps each descriptor number to its open file.
	fds map[uint32]*OpenFile
	// cloexec holds the descriptors exec closes.
	cloexec map[uint32]struct{}

	cwd   string
	umask uint32
	// rlimits holds the resource limits by RLIMIT number.
	rlimits [rlimitNlimits]rlimit
	// nice is the scheduling priority getpriority returns.
	nice int32

	env  map[string]string
	args []string
	// exe is the path of the program the process runs.
	exe string
}

// clone returns a copy of s that shares no maps or slices with it.
func (s procState) clone() procState {
	// Copy the maps and slices. The struct copy holds the rest.
	s.groups = slices.Clone(s.groups)
	s.fds = maps.Clone(s.fds)
	s.cloexec = maps.Clone(s.cloexec)
	s.env = maps.Clone(s.env)
	s.args = slices.Clone(s.args)
	return s
}

// newProcess creates a process with the kernel's environment and its
// standard descriptors on the console.
func newProcess(k *Kernel, pid int, args []string) *Process {
	// Start from the defaults.
	p := &Process{
		procState: procState{
			pid:     pid,
			pgid:    pid,
			sid:     pid,
			fds:     make(map[uint32]*OpenFile),
			cloexec: make(map[uint32]struct{}),
			cwd:     "/",
			umask:   0o022,
			rlimits: defaultRlimits(),
			env:     maps.Clone(k.env),
			args:    args,
		},
		kernel:  k,
		exitCh:  make(chan struct{}),
		started: time.Now(),
	}

	// Open the standard descriptors.
	if c := k.console; c != nil && c.node != nil {
		p.setFD(0, &OpenFile{node: c.node, path: "/dev/console", flags: oRDONLY, tty: c})
		p.setFD(1, &OpenFile{node: c.node, path: "/dev/console", flags: oWRONLY, tty: c})
		p.setFD(2, &OpenFile{node: c.node, path: "/dev/console", flags: oWRONLY, tty: c, stderr: true})
	}
	return p
}

// allocFD returns the lowest unused descriptor number, as POSIX requires of
// open, dup and pipe.
func (p *Process) allocFD() uint32 {
	fd := uint32(0)
	for p.fds[fd] != nil {
		fd++
	}
	return fd
}

// exited reports whether the program has exited.
func (p *Process) exited() bool {
	select {
	case <-p.exitCh:
		return true
	default:
		return false
	}
}

// start runs the guest's _start entry point until the program exits. It
// runs the entry point as the program's first thread when the engine can
// suspend the guest, so the program can start more.
func (p *Process) start(ctx context.Context) error {
	// Find the entry point.
	start := p.inst.ExportedFunction("_start")
	if start == nil {
		return ErrNoStart
	}

	// Run it as a thread, or as a plain call.
	p.threads = newThreads(p)
	if task := p.mainTask("_start"); task != nil {
		return p.threads.run(ctx, task)
	}
	_, err := start.Call(ctx)
	return err
}

// resumeFork runs the fork child from snapshot, the parent's state at its
// fork call, which returns 0 in the child. The child runs as its first
// thread when the engine can suspend the guest.
func (p *Process) resumeFork(ctx context.Context, snapshot engine.Snapshot) error {
	// Run the child as a thread.
	results := []uint64{0}
	if ts, ok := snapshot.(engine.TaskSnapshot); ok && p.threads != nil && p.threads.suspend != nil {
		if task, err := ts.Task(p.inst, results); err == nil {
			return p.threads.run(ctx, task)
		}
	}

	// Or run it as a plain call.
	_, err := snapshot.Resume(ctx, p.inst, results)
	return err
}

// readCString reads a null-terminated string from WASM memory.
func readCString(mem engine.Memory, ptr uint32) string {
	var buf []byte
	for i := range uint32(4096) {
		b, ok := mem.ReadByteAt(ptr + i)
		if !ok || b == 0 {
			break
		}
		buf = append(buf, b)
	}
	return string(buf)
}
