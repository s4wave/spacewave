package kernel

import (
	"context"
	goruntime "runtime"
	"slices"
	"sync"

	"github.com/pkg/errors"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine"
)

// A process runs its threads cooperatively in one instance. Each thread is an
// engine task: a guest call with its own C stack in the guest's memory that a
// host call can suspend. One goroutine, the engine goroutine, runs all guest
// code. Guest code never runs in parallel, so a thread switches only inside a
// host call that blocks.
//
// A process with one thread runs each host call on the engine goroutine, as a
// process without threads does. Once a second thread exists, each host call
// runs on a goroutine of its own, and the right to touch the process passes
// between that goroutine and the engine goroutine like a baton. A call that
// blocks hands the baton back and waits. The engine goroutine then waits for
// the next ready thread. When that is the blocked thread itself, the guest
// never unwinds. When it is another thread, the engine goroutine unwinds the
// blocked thread, with its call still waiting, and rewinds the other one. A
// call that finishes waiting queues its thread as ready and continues once it
// is granted the baton again.

// guestThreadStart is the function the kernel calls to start a thread. It
// takes the thread's entry function, as a table index, and its argument, and
// returns the thread's result. The kernel adds it to a guest that has a
// function table and does not export it.
const guestThreadStart = "__wasivm_thread_start"

// guestTLSBase is the global holding the base of a guest's thread-local
// storage, which each thread has its own value of.
const guestTLSBase = "__tls_base"

// defaultThreadStack is the size of the C stack the kernel allocates for a
// thread created without one.
const defaultThreadStack = 256 << 10

// threadStackAlign is the alignment of a thread's initial stack pointer.
const threadStackAlign = 16

// threadExit is the panic that ends the calling thread with a result, as
// ProcessExitError ends the process.
type threadExit struct {
	// retval is the result a join of the thread returns.
	retval uint32
}

// Error describes the exit, which the thread's guest call returns.
func (e *threadExit) Error() string {
	return "thread exit"
}

// guestStack is a region of guest memory holding a thread's C stack.
type guestStack struct {
	base uint32
	size uint32
}

// thread is one thread of a process.
type thread struct {
	// set is the threads the thread belongs to.
	set *threads
	// tid is the thread's id, which is the process id for the first thread.
	tid int
	// main records that returning from the thread's guest call exits the
	// process, as returning from main does.
	main bool
	// task is the thread's guest call.
	task engine.Task
	// call is the host call the thread is in while that call runs on its
	// own goroutine, or nil.
	call *threadCall

	// sp and tls are the thread's stack pointer and thread-local storage
	// base while another thread's are loaded in the instance.
	sp  uint64
	tls uint64
	// pointer is the word the guest's C library keeps for the thread.
	pointer uint32
	// sigMask holds the signals the thread blocks, which the process's
	// sigMu guards.
	sigMask uint64
	// stack is the thread's C stack, which the kernel reclaims at the
	// thread's exit when owned is set.
	stack guestStack
	owned bool

	// exitCh closes when the thread has exited and retval is final.
	exitCh chan struct{}
	retval uint32
	// exited, detached and joining record that the thread has exited, that
	// no join collects it, and that a join is waiting for it.
	exited   bool
	detached bool
	joining  bool
}

// threadEvent is what a host call's goroutine reports when it hands the
// baton back to the engine goroutine.
type threadEvent int

// The events of a host call.
const (
	// threadParked reports that the call blocks.
	threadParked threadEvent = iota
	// threadDone reports that the call returned or panicked.
	threadDone
)

// threadCallKey is the context key of the threadCall a host call runs as.
type threadCallKey struct{}

// threadCall is one host call running on its own goroutine.
type threadCall struct {
	// t is the calling thread.
	t *thread
	// events carries each handover of the baton to the engine goroutine,
	// and grant each handover back.
	events chan threadEvent
	grant  chan struct{}

	// result is the call's result, errno the WASI errno it failed with,
	// and panicked the value it panicked with, once finished is set.
	result   uint64
	errno    uint32
	panicked any
	finished bool
}

// threads is the threads of one process and their scheduler. The baton
// guards every field without a lock of its own.
type threads struct {
	p *Process
	// suspend suspends the running thread, or is nil when the engine
	// cannot.
	suspend engine.SuspendRuntime
	// running records that the process runs as a task, so it can start
	// more threads.
	running bool

	// all holds each thread by id until it is joined or, when detached,
	// until it exits. live counts those that have not exited.
	all  map[int]*thread
	live int
	// current is the thread the engine goroutine runs, loaded the one
	// whose stack pointer the instance holds, and chosen the one a
	// suspended host call picked to run next.
	current *thread
	loaded  *thread
	chosen  *thread
	// sp and tls are the instance's stack pointer and thread-local storage
	// base, or nil when the guest has none the kernel can set.
	sp  engine.Global
	tls engine.Global
	// stacks holds the kernel's stacks of exited threads, for reuse.
	stacks []guestStack

	// mu guards ready, the threads that can run in arrival order, of
	// which those before head have run. A thread is ready when it is new
	// or when its blocked host call finished waiting. wake holds a token
	// while ready may hold a thread.
	mu    sync.Mutex
	ready []*thread
	head  int
	wake  chan struct{}
	// dead closes when the process is over, releasing each host call that
	// waits for the baton. calls counts the host call goroutines.
	dead  chan struct{}
	calls sync.WaitGroup
}

// newThreads returns the threads of p, whose instance runs its first thread.
func newThreads(p *Process) *threads {
	// Start with the first thread, which the instance is loaded with.
	main := &thread{tid: p.pid, main: true, exitCh: make(chan struct{})}
	ts := &threads{
		p:       p,
		all:     map[int]*thread{main.tid: main},
		live:    1,
		current: main,
		loaded:  main,
		wake:    make(chan struct{}, 1),
		dead:    make(chan struct{}),
	}
	main.set = ts

	// Give the first thread the mask the process starts with.
	p.sigMu.Lock()
	main.sigMask = p.sigMask
	p.sigMu.Unlock()

	// Find what switching threads needs of the engine and the guest.
	if p.kernel != nil {
		ts.suspend, _ = p.kernel.runtime.(engine.SuspendRuntime)
	}
	if p.inst != nil {
		ts.sp = settableGlobal(p.inst, guestStackPointer)
		ts.tls = settableGlobal(p.inst, guestTLSBase)
	}
	return ts
}

// settableGlobal returns the exported global name of inst, or nil when inst
// has none or the kernel cannot set it.
func settableGlobal(inst engine.Instance, name string) engine.Global {
	g := inst.ExportedGlobal(name)
	if m, ok := g.(engine.MutableGlobal); ok && !m.Mutable() {
		return nil
	}
	return g
}

// sigThread returns the thread the host call under ctx runs for: the one
// whose call runs on its own goroutine, or else the running thread.
func (p *Process) sigThread(ctx context.Context) *thread {
	if c, _ := ctx.Value(threadCallKey{}).(*threadCall); c != nil {
		return c.t
	}
	return p.threadSet().current
}

// threadSet returns the process's threads, creating them for a process that
// did not start through its entry point.
func (p *Process) threadSet() *threads {
	if p.threads == nil {
		p.threads = newThreads(p)
	}
	return p.threads
}

// mainTask returns the task that runs the export name as the process's first
// thread, or nil when the engine or the guest cannot suspend a call.
func (p *Process) mainTask(name string) engine.Task {
	tasker, ok := p.inst.(engine.Tasker)
	if !ok || p.threads.suspend == nil {
		return nil
	}
	return tasker.Task(name)
}

// fork returns the threads of child, a fork of the process taken in the
// running thread. The child has that thread alone, as fork copies only its
// caller, with that thread's signal mask, and reuses the stacks of the
// others.
func (ts *threads) fork(child *Process) *threads {
	// Start the child with the calling thread's signal mask.
	cur := ts.current
	ts.p.sigMu.Lock()
	child.sigMask = cur.sigMask
	ts.p.sigMu.Unlock()

	// Give that thread the caller's stack and C library state.
	cts := newThreads(child)
	first := cts.current
	first.main = cur.main
	first.pointer = cur.pointer
	first.stack, first.owned = cur.stack, cur.owned

	// Free the stacks of the threads the child does not have.
	cts.stacks = append(cts.stacks, ts.stacks...)
	for _, t := range ts.all {
		if t != cur && !t.exited && t.owned {
			cts.stacks = append(cts.stacks, t.stack)
		}
	}
	return cts
}

// run runs the process's threads, starting with task as the first, until
// the process exits. It returns nil when the first thread returns or the
// last thread exits, and else the error that ended the process. No host call
// goroutine outlives it.
func (ts *threads) run(ctx context.Context, task engine.Task) error {
	// Give the threads a context that ends with the process, and end the
	// host calls still blocked once it is over.
	ctx, cancel := context.WithCancel(ctx)
	defer ts.shutdown(cancel)
	ts.current.task = task
	ts.running = true

	// Run one thread at a time until the process is over.
	next := ts.current
	for {
		// Take the thread a suspended host call chose, or wait for one. A
		// killed process runs none.
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		t := next
		next = nil
		if t == nil {
			t = ts.pick(ctx)
		}
		if t == nil {
			return context.Cause(ctx)
		}
		ts.current = t
		ts.load(t)

		// Let the thread's host call finish first. A call that blocks
		// again leaves the thread unwound.
		if c := t.call; c != nil && !c.finished {
			if c.resume() == threadParked {
				continue
			}
		}

		// A call that ended its thread or the process leaves nothing to
		// rewind to: drop the unwound guest call.
		if err := t.call.exit(); err != nil {
			t.call = nil
			if over, err := ts.finish(t, nil, err); over {
				return err
			}
			continue
		}

		// Run the thread until a host call suspends it or it is over.
		results, done, err := t.task.Resume(ctx)
		if !done && err == nil {
			next, ts.chosen = ts.chosen, nil
			continue
		}
		if over, err := ts.finish(t, results, err); over {
			return err
		}
	}
}

// shutdown ends the host calls still blocked when the process is over and
// waits for their goroutines. cancel ends the context they wait under.
func (ts *threads) shutdown(cancel context.CancelFunc) {
	cancel()
	close(ts.dead)
	ts.calls.Wait()
}

// finish records the end of t's guest call, which returned results or
// failed with err. It reports whether the process is over, and then the
// error that ended it.
func (ts *threads) finish(t *thread, results []uint64, err error) (bool, error) {
	// Tell a thread's exit from the end of the process.
	var exit *threadExit
	var retval uint32
	switch {
	case errors.As(err, &exit):
		retval = exit.retval
	case err != nil:
		return true, err
	case t.main:
		return true, nil
	case len(results) != 0:
		retval = uint32(results[0])
	}

	// End the thread, waking its join, and leave the signals it alone
	// let through to the threads that remain.
	t.exited, t.retval = true, retval
	close(t.exitCh)
	ts.p.sigMu.Lock()
	ts.p.updateSigMaskLocked(ts)
	ts.p.sigMu.Unlock()

	// Reclaim its stack, and its record unless a join collects it.
	if t.owned {
		ts.stacks = append(ts.stacks, t.stack)
	}
	if t.detached {
		delete(ts.all, t.tid)
	}
	ts.live--
	return ts.live == 0, nil
}

// exit returns the error a finished call ended its thread or the process
// with, or nil for a call that returns to the guest, as one does that failed
// with a jump the guest lands.
func (c *threadCall) exit() error {
	// Only a finished call that panicked with an error ends anything.
	if c == nil || !c.finished {
		return nil
	}
	err, ok := c.panicked.(error)
	if !ok {
		return nil
	}

	// Tell the exits from the other errors.
	var exit *threadExit
	var procExit *ProcessExitError
	if errors.As(err, &exit) || errors.As(err, &procExit) {
		return err
	}
	return nil
}

// load makes t the thread whose stack pointer and thread-local storage the
// instance holds, saving those of the thread loaded before.
func (ts *threads) load(t *thread) {
	// Save the loaded thread's globals.
	old := ts.loaded
	if old == t {
		return
	}
	if ts.sp != nil {
		old.sp = ts.sp.Get()
		ts.sp.Set(t.sp)
	}
	if ts.tls != nil {
		old.tls = ts.tls.Get()
		ts.tls.Set(t.tls)
	}
	ts.loaded = t
}

// queue adds t to the ready threads and wakes the engine goroutine.
func (ts *threads) queue(t *thread) {
	// Add the thread.
	ts.mu.Lock()
	ts.ready = append(ts.ready, t)
	ts.mu.Unlock()

	// Leave a token for the engine goroutine unless one is there.
	select {
	case ts.wake <- struct{}{}:
	default:
	}
}

// pick waits for a ready thread and returns the first, or nil once ctx,
// the process's context, has ended: a killed process runs no thread and
// grants no host call the baton. Every thread that is not ready is blocked
// in a host call, which queues it when its wait ends.
func (ts *threads) pick(ctx context.Context) *thread {
	for {
		// Run nothing for a process that is over.
		if ctx.Err() != nil {
			return nil
		}

		// Take the first ready thread.
		if t := ts.pop(); t != nil {
			return t
		}

		// Wait for a thread to become ready.
		select {
		case <-ts.wake:
		case <-ctx.Done():
		}
	}
}

// pop removes the first ready thread and returns it, or nil when none is
// ready. It keeps no reference to the thread in the queue.
func (ts *threads) pop() *thread {
	// Take the thread at the head.
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.head == len(ts.ready) {
		return nil
	}
	t := ts.ready[ts.head]
	ts.ready[ts.head] = nil
	ts.head++

	// Reuse the queue's storage once the taken threads fill half of it.
	switch {
	case ts.head == len(ts.ready):
		ts.ready, ts.head = ts.ready[:0], 0
	case ts.head > len(ts.ready)/2:
		ts.ready = slices.Delete(ts.ready, 0, ts.head)
		ts.head = 0
	}
	return t
}

// switching reports whether the running thread's host calls run on their
// own goroutines: another thread exists to switch to, or the thread is
// rewinding to a call that ran so.
func (ts *threads) switching() bool {
	return ts.live > 1 || ts.current.call != nil
}

// hostCall runs fn for the running thread on a goroutine of its own and
// returns its result and the WASI errno it failed with. While the call
// blocks, it runs whichever thread is ready first: when that is another one,
// it suspends the running thread through sus and reports false, and the
// thread's rewind calls it again for the result. A process killed while the
// call blocks ends here, with the call left for the teardown.
func (ts *threads) hostCall(ctx context.Context, sus engine.Suspender, fn hostFunc, args []uint64) (uint64, uint32, bool) {
	// Start the call, or find the one the thread rewinds to, which
	// finished before the rewind.
	t := ts.current
	c := t.call
	event := threadDone
	if c == nil {
		c = &threadCall{t: t, events: make(chan threadEvent, 1), grant: make(chan struct{}, 1)}
		t.call = c
		ts.calls.Add(1)
		ts.p.kernel.threadCalls.Add(1)
		go c.run(ctx, fn, args)
		event = <-c.events
	}

	// While the call blocks, wait for the first ready thread. The call's
	// own thread continues in place, and another one takes over.
	for event == threadParked {
		next := ts.pick(ctx)
		if next == nil {
			panic(context.Cause(ctx))
		}
		if next != t {
			ts.chosen = next
			ts.p.kernel.threadSwitches.Add(1)
			sus.Suspend()
			return 0, 0, false
		}
		event = c.resume()
	}

	// Return as the call did, unless the process was killed meanwhile: its
	// guest must not run on.
	t.call = nil
	switch {
	case c.panicked != nil:
		panic(c.panicked)
	case ctx.Err() != nil:
		panic(context.Cause(ctx))
	}
	return c.result, c.errno, true
}

// run runs fn as the call on the call's goroutine, holding the baton, and
// hands the baton back with the result or the panic.
func (c *threadCall) run(ctx context.Context, fn hostFunc, args []uint64) {
	// Report the end of the call, carrying a panic such as an exit to the
	// engine goroutine.
	ts := c.t.set
	defer ts.calls.Done()
	defer func() {
		c.panicked = recover()
		c.finished = true
		c.send(threadDone)
	}()

	// Run the function as the thread's process.
	p := ts.p
	c.result, c.errno = p.kernel.callLocked(context.WithValue(ctx, threadCallKey{}, c), p, fn, args)
}

// send hands the baton to the engine goroutine with event, unless the
// process is over.
func (c *threadCall) send(event threadEvent) {
	select {
	case c.events <- event:
	case <-c.t.set.dead:
	}
}

// resume hands the baton to the call's goroutine and waits for it back.
func (c *threadCall) resume() threadEvent {
	c.grant <- struct{}{}
	return <-c.events
}

// park runs wait, which blocks, without the baton, so another thread runs in
// the meantime. Then it queues the thread and waits for the baton again. A
// process that is over lets the call continue to its end at once.
func (c *threadCall) park(wait func()) {
	// Hand the baton back and wait.
	ts := c.t.set
	c.send(threadParked)
	wait()

	// Queue for the baton.
	ts.queue(c.t)
	select {
	case <-c.grant:
	case <-ts.dead:
	}
}

// yield queues the call's thread behind the ready ones and hands the baton
// back until its turn comes again.
func (c *threadCall) yield() {
	// Let the calls whose waits ended queue their threads, which then run
	// before this one. On the browser engine every goroutine shares one
	// JavaScript thread, so such a call, a timer or a kill runs only once
	// this goroutine yields: a thread that spins on yield would starve them.
	ts := c.t.set
	goruntime.Gosched()

	// Queue behind them, so threads that yield in turn run in turn.
	ts.queue(c.t)

	// Hand the baton back and wait for it.
	c.send(threadParked)
	select {
	case <-c.grant:
	case <-ts.dead:
	}
}

// threadCallOf returns the threadCall the host call under ctx runs as, or nil
// for a call that cannot hand the baton back: one on the engine goroutine, or
// one a guest function makes that a threadCall called.
func threadCallOf(ctx context.Context) *threadCall {
	c, _ := ctx.Value(threadCallKey{}).(*threadCall)
	if c == nil || c.t.set.suspend.Suspender(ctx) == nil {
		return nil
	}
	return c
}

// allocStack returns a C stack of at least size bytes for a new thread:
// one an exited thread left, or new pages of guest memory.
func (ts *threads) allocStack(size uint32) (guestStack, bool) {
	// Round the size up to whole pages.
	if size == 0 {
		size = defaultThreadStack
	}
	pages := (uint64(size) + wasmPageSize - 1) / wasmPageSize
	if pages*wasmPageSize > 1<<31 {
		return guestStack{}, false
	}
	size = uint32(pages * wasmPageSize)

	// Reuse a stack that is large enough.
	for i, s := range ts.stacks {
		if s.size >= size {
			ts.stacks = slices.Delete(ts.stacks, i, i+1)
			return s, true
		}
	}

	// Grow the memory by a new one.
	prev, ok := ts.p.inst.Memory().Grow(uint32(pages))
	if !ok {
		return guestStack{}, false
	}
	return guestStack{base: prev * wasmPageSize, size: size}, true
}

// threadCreate starts a thread that calls the guest function entry with arg
// and returns its id. The thread runs on the stack of size bytes at stack, or
// on one the kernel allocates when stack is 0, with tls as its thread-local
// storage base, or the caller's when tls is 0. The thread starts with the
// caller's signal mask and first runs when the caller blocks or yields. A
// guest whose calls the engine cannot suspend, or whose stack pointer the
// kernel cannot set, gets EAGAIN, and one without thread-local storage EINVAL
// for a tls.
func (p *Process) threadCreate(entry, arg, stack, size, tls uint32) uint64 {
	// Refuse a process that cannot switch threads: one that does not run
	// as a task, or whose threads would share one C stack.
	ts := p.threadSet()
	tasker, ok := p.inst.(engine.Tasker)
	switch {
	case !ok || !ts.running:
		return negErrno(EAGAIN)
	case tls != 0 && ts.tls == nil:
		return negErrno(EINVAL)
	case ts.sp == nil:
		return negErrno(EAGAIN)
	}

	// Make the thread's guest call.
	task := tasker.Task(guestThreadStart, uint64(entry), uint64(arg))
	if task == nil {
		return negErrno(EAGAIN)
	}

	// Find its stack.
	st, owned := guestStack{base: stack, size: size}, stack == 0
	switch {
	case owned:
		if st, ok = ts.allocStack(size); !ok {
			return negErrno(ENOMEM)
		}
	case size < threadStackAlign || uint64(stack)+uint64(size) > uint64(p.inst.Memory().Size()):
		return negErrno(EINVAL)
	}

	// Start the thread at the top of its stack, with the caller's
	// thread-local storage unless it has its own, and the caller's mask.
	t := &thread{
		set:    ts,
		tid:    p.kernel.procs.allocPID(),
		task:   task,
		sp:     uint64((st.base + st.size) &^ (threadStackAlign - 1)),
		tls:    uint64(tls),
		stack:  st,
		owned:  owned,
		exitCh: make(chan struct{}),
	}
	if tls == 0 && ts.tls != nil {
		t.tls = ts.tls.Get()
	}
	p.sigMu.Lock()
	t.sigMask = ts.current.sigMask
	p.sigMu.Unlock()

	// Queue it behind the threads that are ready.
	ts.all[t.tid] = t
	ts.live++
	ts.queue(t)
	return uint64(t.tid)
}

// threadJoin waits for the thread tid to exit and writes its result at
// retvalPtr unless that is 0. Each thread can be joined once. It fails with
// ESRCH for no such thread, EDEADLK for the caller itself, EINVAL for a
// thread that is detached or being joined, and EFAULT for a retvalPtr
// outside the guest's memory, which leaves the thread joinable. A caught
// signal does not end the wait, as pthread_join never returns EINTR: its
// handler runs when the join returns.
func (p *Process) threadJoin(ctx context.Context, tid int, retvalPtr uint32) uint64 {
	// Find the thread, which must be another, joinable one.
	ts := p.threadSet()
	t := ts.all[tid]
	switch {
	case t == nil:
		return negErrno(ESRCH)
	case t == ts.current:
		return negErrno(EDEADLK)
	case t.detached || t.joining:
		return negErrno(EINVAL)
	}

	// Wait for its exit, which only the end of the process precedes.
	t.joining = true
	if !t.exited && !wait(ctx, t.exitCh) {
		t.joining = false
		return negErrno(EINTR)
	}

	// Hand over its result, then collect it.
	if retvalPtr != 0 && !p.inst.Memory().WriteUint32Le(retvalPtr, t.retval) {
		t.joining = false
		return negErrno(EFAULT)
	}
	delete(ts.all, tid)
	return 0
}

// threadExit ends the calling thread with retval as its result. In a process
// that cannot have a second thread it ends the process with status 0, as the
// exit of a last thread does.
func (p *Process) threadExit(retval uint32) {
	if !p.threadSet().running {
		panic(&ProcessExitError{})
	}
	panic(&threadExit{retval: retval})
}

// threadDetach makes the thread tid release itself at its exit, so that no
// join collects it.
func (p *Process) threadDetach(tid int) uint64 {
	// Find the thread, which must be joinable.
	ts := p.threadSet()
	t := ts.all[tid]
	switch {
	case t == nil:
		return negErrno(ESRCH)
	case t.detached || t.joining:
		return negErrno(EINVAL)
	}

	// Release it now when it has exited already.
	t.detached = true
	if t.exited {
		delete(ts.all, tid)
	}
	return 0
}

// threadYield lets the other ready threads run before the caller continues.
// A process with one thread yields to the other processes.
func (p *Process) threadYield(ctx context.Context) {
	// Yield the processor without the kernel lock.
	c := threadCallOf(ctx)
	if c == nil {
		blocking(ctx, goruntime.Gosched)
		return
	}

	// Or yield to the threads that are ready.
	k := p.kernel
	k.mu.Unlock()
	c.yield()
	k.mu.Lock()
	k.caller = p
}

// threadFunctions returns the thread and futex functions of the env module.
// Each returns a negative errno in the guest's numbering on failure, as the
// pthread functions return their errors rather than setting errno.
func threadFunctions() map[string]hostFunc {
	return map[string]hostFunc{
		"__wasivm_thread_create": {"iiiiii", func(_ context.Context, p *Process, a []uint64) uint64 {
			return guestErrno(p.threadCreate(uint32(a[0]), uint32(a[1]), uint32(a[2]), uint32(a[3]), uint32(a[4])))
		}},
		"__wasivm_thread_exit": {"vi", func(_ context.Context, p *Process, a []uint64) uint64 {
			p.threadExit(uint32(a[0]))
			return 0
		}},
		"__wasivm_thread_join": {"iii", func(ctx context.Context, p *Process, a []uint64) uint64 {
			return guestErrno(p.threadJoin(ctx, int(int32(a[0])), uint32(a[1])))
		}},
		"__wasivm_thread_detach": {"ii", func(_ context.Context, p *Process, a []uint64) uint64 {
			return guestErrno(p.threadDetach(int(int32(a[0]))))
		}},
		"__wasivm_thread_self": {"i", func(_ context.Context, p *Process, _ []uint64) uint64 {
			return uint64(p.threadSet().current.tid)
		}},
		"__wasivm_thread_yield": {"i", func(ctx context.Context, p *Process, _ []uint64) uint64 {
			p.threadYield(ctx)
			return 0
		}},
		"__wasivm_thread_pointer": {"i", func(_ context.Context, p *Process, _ []uint64) uint64 {
			return uint64(p.threadSet().current.pointer)
		}},
		"__wasivm_thread_set_pointer": {"vi", func(_ context.Context, p *Process, a []uint64) uint64 {
			p.threadSet().current.pointer = uint32(a[0])
			return 0
		}},
		"__wasivm_futex_wait": {"iiij", func(ctx context.Context, p *Process, a []uint64) uint64 {
			return guestErrno(p.futexWait(ctx, uint32(a[0]), uint32(a[1]), int64(a[2])))
		}},
		"__wasivm_futex_wake": {"iii", func(_ context.Context, p *Process, a []uint64) uint64 {
			return guestErrno(p.futexWake(uint32(a[0]), uint32(a[1])))
		}},
	}
}

// guestErrno converts a syscall result that is a negative Linux errno to the
// negative errno in the guest's numbering, and returns any other unchanged.
func guestErrno(result uint64) uint64 {
	if !errnoFailed(result) {
		return result
	}
	return negErrno(wasiErrno(uint32(-result)))
}
