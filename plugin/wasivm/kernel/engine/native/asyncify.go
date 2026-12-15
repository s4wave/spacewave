package native

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/tetratelabs/wazero/api"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine"
)

// A guest transformed with Binaryen's Asyncify pass (wasm-opt --asyncify)
// can unwind its call stack into a buffer and rewind it later. Host calls
// block their goroutine, so the engine unwinds only for a snapshot: the host
// import starts the unwind, the export returns, and the guest call copies the
// unwound stack out of guest memory. It then copies the stack back and calls
// the export again to rewind. The rewound import returns the host call's
// results. Restoring the copy rewinds to the same import with other results,
// in the same instance or in a fork of it.
//
// A task is a guest call a host call can suspend: the guest unwinds as for a
// snapshot, but the call returns to its caller with the unwound stack kept
// aside. Resuming the task rewinds it to the import, which runs its host
// function again. The kernel switches between the threads of a process this
// way.

// pageSize is the size of a WebAssembly memory page.
const pageSize = 65536

// unwindPages is the size in pages of the region holding an unwound stack.
const unwindPages = 4

// unwindHeader is the size of the Asyncify data header at the start of the
// region, which the unwound stack follows.
const unwindHeader = 8

// errUnwindBounds reports an unwound stack that does not lie in the region.
var errUnwindBounds = errors.New("unwound stack outside the unwind region")

// errNotUnwound is the error of restoring a capture before the guest unwound
// to it, or after its host call failed.
var errNotUnwound = errors.New("restore of a snapshot the guest has not unwound to")

// errSuspendedCapture is the error of a host call that both took a snapshot
// and suspended its task. A capture rewinds at once, which a suspension
// cannot.
var errSuspendedCapture = errors.New("host call suspended its task after taking a snapshot")

// errTaskOver is the error of resuming a task whose call returned or failed.
var errTaskOver = errors.New("resume of a task that is over")

// errTaskNested is the error of resuming a task while another guest call of
// its instance is in progress.
var errTaskNested = errors.New("resume of a task inside another guest call")

// hostFunc is a kernel host function.
type hostFunc = func(ctx context.Context, inst engine.Instance, stack []uint64) error

// frameKey is the context key of the frame a host call runs in.
type frameKey struct{}

// callStack is the guest calls in progress on one instance, innermost last,
// and the unwinder that suspends them. A host call may call into the guest
// again, as a signal handler does.
type callStack struct {
	// unwinder suspends the guest, or is nil when the guest is not
	// transformed with Asyncify.
	unwinder *unwinder
	// frames are the guest calls in progress, innermost last.
	frames []*frame
}

// top returns the innermost guest call, or nil.
func (s *callStack) top() *frame {
	if len(s.frames) == 0 {
		return nil
	}
	return s.frames[len(s.frames)-1]
}

// frame is one guest call in progress.
type frame struct {
	// calls is the stack the frame is on.
	calls *callStack
	// inst is the instance the call runs in, which its host calls receive.
	inst engine.Instance
	// depth is the frame's index in the stack.
	depth int
	// name, fn and args are the export the call runs and its arguments.
	// A rewind calls the export again.
	name string
	fn   api.Function
	args []uint64

	// capture is the capture the running host call took, or nil.
	capture *capture
	// unwound is the capture the guest is unwinding to, or nil.
	unwound *capture
	// rewinding and resume record whether the guest is rewinding to a host
	// import and the results that import returns, respectively.
	rewinding bool
	resume    []uint64

	// task records whether the frame is the call of a task, which a host
	// call can suspend.
	task bool
	// suspend is set by a host call that suspends the task, and suspending
	// while the guest unwinds for it.
	suspend    bool
	suspending bool
	// suspended is the unwound stack of the suspended task, and held records
	// that the task is suspended.
	suspended []byte
	held      bool
	// reenter makes the import the guest rewinds to run its host function
	// again, as a resumed task does, instead of returning resume.
	reenter bool
}

// frameOf returns the frame of the host call running under ctx, or nil.
func frameOf(ctx context.Context) *frame {
	fr, _ := ctx.Value(frameKey{}).(*frame)
	return fr
}

// call runs fn, the export name of inst, with args as a new frame on the
// stack. When rewind is set, the call first rewinds to that unwound stack,
// whose host import then returns resume.
func (s *callStack) call(
	ctx context.Context,
	inst engine.Instance,
	name string,
	fn api.Function,
	args []uint64,
	rewind []byte,
	resume []uint64,
) ([]uint64, error) {
	// Run the call as a frame no host call can suspend, so it returns only
	// when the guest does.
	fr := &frame{calls: s, inst: inst, name: name, fn: fn, args: args}
	results, _, err := s.run(ctx, fr, rewind != nil, rewind, resume)
	return results, err
}

// run pushes fr on the stack and calls its export until the guest returns,
// reporting true, or a host call suspends the frame's task, reporting false.
// When rewound is set, the call first rewinds to the unwound stack rewind,
// whose host import then returns resume or, for a frame set to reenter, runs
// again.
func (s *callStack) run(
	ctx context.Context,
	fr *frame,
	rewound bool,
	rewind []byte,
	resume []uint64,
) ([]uint64, bool, error) {
	// Push the frame, rewinding it first when it resumes an unwound stack.
	fr.depth = len(s.frames)
	ctx = context.WithValue(ctx, frameKey{}, fr)
	s.frames = append(s.frames, fr)
	defer func() { s.frames = s.frames[:fr.depth] }()
	if rewound {
		if err := fr.rewind(ctx, rewind, resume); err != nil {
			return nil, false, err
		}
	}

	// Call the export until the guest returns or suspends. A restore that
	// targets this frame, or a capture the guest unwound to, rewinds it and
	// calls again.
	for {
		// Run the guest until it returns, unwinds or fails.
		results, err := fr.fn.Call(ctx, fr.args...)
		if err != nil {
			fr.abandon()
			var rs *restore
			if !errors.As(err, &rs) || rs.frame != fr {
				return nil, false, err
			}
			if err := fr.rewind(ctx, rs.stack, rs.results); err != nil {
				return nil, false, err
			}
			continue
		}

		// Keep the stack of a suspended task for its next resume.
		if fr.suspending {
			fr.suspending = false
			stack, err := s.unwinder.stopUnwind(ctx)
			if err != nil {
				return nil, false, err
			}
			fr.suspended, fr.held = stack, true
			return nil, false, nil
		}
		c := fr.unwound
		if c == nil {
			return results, true, nil
		}

		// Complete the capture and rewind to its host call.
		fr.unwound = nil
		stack, err := s.unwinder.stopUnwind(ctx)
		if err != nil {
			close(c.done)
			return nil, false, err
		}
		c.stack = stack
		close(c.done)
		if err := fr.rewind(ctx, stack, c.results); err != nil {
			return nil, false, err
		}
	}
}

// suspendable reports whether the frame's guest is transformed with Asyncify,
// so a host call can snapshot it.
func (fr *frame) suspendable() bool {
	return fr.calls.unwinder != nil
}

// outer returns the frame at depth on the frame's stack, or nil when the stack
// is not that deep.
func (fr *frame) outer(depth int) *frame {
	if depth >= len(fr.calls.frames) {
		return nil
	}
	return fr.calls.frames[depth]
}

// takeCapture returns the capture of the running host call, starting it on the
// first snapshot. The host call unwinds the guest to it once it returns.
func (fr *frame) takeCapture() *capture {
	if fr.capture == nil {
		fr.capture = &capture{
			depth: fr.depth,
			name:  fr.name,
			args:  fr.args,
			done:  make(chan struct{}),
		}
	}
	return fr.capture
}

// rewind starts rewinding the frame's guest to the host import of stack,
// which then returns resume. The caller then calls the export again.
func (fr *frame) rewind(ctx context.Context, stack []byte, resume []uint64) error {
	fr.rewinding = true
	fr.resume = resume
	return fr.calls.unwinder.startRewind(ctx, stack)
}

// abandon ends the captures of a guest call that failed, so a fork waiting
// to resume from one fails too.
func (fr *frame) abandon() {
	for _, c := range []*capture{fr.capture, fr.unwound} {
		if c != nil {
			close(c.done)
		}
	}
	fr.capture, fr.unwound = nil, nil
}

// hostCall runs the host function fn in the frame, with its arguments and
// results in stack. A rewinding guest re-enters the import it unwound from, which
// returns the finished call's results. A host call that took a snapshot
// unwinds the guest.
func (fr *frame) hostCall(ctx context.Context, fn hostFunc, stack []uint64) error {
	// Return the results of the call the guest rewinds to. A resumed task
	// ends its rewind and runs the call again.
	if fr.rewinding {
		fr.rewinding = false
		if !fr.reenter {
			copy(stack, fr.resume)
			fr.resume = nil
			return fr.calls.unwinder.stopRewind(ctx)
		}
		fr.reenter = false
		if err := fr.calls.unwinder.stopRewind(ctx); err != nil {
			return err
		}
	}

	// Run the call, then unwind to suspend the task when the call asked to.
	if err := fn(ctx, fr.inst, stack); err != nil {
		return err
	}
	if fr.suspend {
		fr.suspend = false
		if fr.capture != nil {
			return errSuspendedCapture
		}
		fr.suspending = true
		return fr.calls.unwinder.startUnwind(ctx)
	}

	// Unwind to complete a capture the call took.
	c := fr.capture
	if c == nil {
		return nil
	}
	fr.capture = nil
	c.results = slices.Clone(stack)
	fr.unwound = c
	return fr.calls.unwinder.startUnwind(ctx)
}

// capture is the guest stack unwound at one host call.
type capture struct {
	// depth, name and args are those of the frame the host call ran in.
	depth int
	name  string
	args  []uint64
	// results are the host call's results, which the rewind after the
	// unwind returns.
	results []uint64

	// done closes once stack is set, or once the guest call failed without
	// completing the capture.
	done chan struct{}
	// stack is the unwound stack.
	stack []byte
}

// snapshotter captures the state of the host call running in a frame.
type snapshotter struct {
	fr *frame
}

// Snapshot captures the call stack of the running host call.
func (s snapshotter) Snapshot() engine.Snapshot {
	return snapshot{c: s.fr.takeCapture()}
}

// snapshot is the guest stack of one host call.
type snapshot struct {
	c *capture
}

// Restore resumes the guest call running under ctx at the capture. It does
// not return: the restore panics through the guest to the frame's call.
func (s snapshot) Restore(ctx context.Context, returnValues []uint64) {
	// Find the frame at the capture's depth.
	var target *frame
	if fr := frameOf(ctx); fr != nil {
		target = fr.outer(s.c.depth)
	}
	if target == nil {
		panic(errors.New("restore outside the guest call of its snapshot"))
	}
	if s.c.stack == nil {
		panic(errNotUnwound)
	}
	panic(&restore{
		frame:   target,
		stack:   s.c.stack,
		results: slices.Clone(returnValues),
	})
}

// Resume runs the captured guest call in inst, a fork of the instance the
// capture was taken in.
func (s snapshot) Resume(ctx context.Context, inst engine.Instance, returnValues []uint64) ([]uint64, error) {
	// Wait for the capture.
	select {
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case <-s.c.done:
	}
	if s.c.stack == nil {
		return nil, errNotUnwound
	}

	// Rewind a new outermost frame of inst to it.
	target, ok := inst.(*Instance)
	if !ok {
		return nil, errors.New("resume outside a fork of the snapshot's instance")
	}
	return target.resume(ctx, s.c, slices.Clone(returnValues))
}

// Task returns a task of inst, a fork of the instance the capture was taken
// in, that runs the captured guest call from the capture.
func (s snapshot) Task(inst engine.Instance, returnValues []uint64) (engine.Task, error) {
	// Find the captured export in the fork.
	target, ok := inst.(*Instance)
	if !ok || target.calls.unwinder == nil || s.c.depth != 0 {
		return nil, errors.New("task outside a fork of the snapshot's instance")
	}
	fn := target.mod.ExportedFunction(s.c.name)
	if fn == nil {
		return nil, errors.Errorf("task of missing export %s", s.c.name)
	}

	// Start the task at the capture.
	fr := &frame{calls: target.calls, inst: target, name: s.c.name, fn: fn, args: s.c.args, task: true}
	return &task{fr: fr, start: s.c, results: slices.Clone(returnValues)}, nil
}

// task is a guest call that host calls can suspend. Its frame lives as long
// as the call and is on its instance's stack only while the task runs.
type task struct {
	// fr is the frame of the call.
	fr *frame
	// start is the capture the first Resume rewinds to, whose host import
	// then returns results. It is nil for a task that starts at its export.
	start   *capture
	results []uint64
	// over is set once the call returned or failed.
	over bool
}

// Resume runs the call until it returns or a host call suspends it.
func (t *task) Resume(ctx context.Context) ([]uint64, bool, error) {
	// A task runs as the outermost guest call of its instance.
	fr := t.fr
	switch {
	case t.over:
		return nil, false, errTaskOver
	case len(fr.calls.frames) != 0:
		return nil, false, errTaskNested
	}

	// Choose the stack to rewind to: the capture of a fork's first resume,
	// or the stack the task was suspended with.
	var rewound bool
	var rewind []byte
	var resume []uint64
	switch {
	case t.start != nil:
		c := t.start
		t.start = nil
		select {
		case <-ctx.Done():
			t.over = true
			return nil, false, context.Cause(ctx)
		case <-c.done:
		}
		if c.stack == nil {
			t.over = true
			return nil, false, errNotUnwound
		}
		rewound, rewind, resume = true, c.stack, t.results
	case fr.held:
		rewound, rewind = true, fr.suspended
		fr.suspended, fr.held, fr.reenter = nil, false, true
	}

	// Run the call.
	results, done, err := fr.calls.run(ctx, fr, rewound, rewind, resume)
	t.over = done || err != nil
	return results, done, err
}

// suspender suspends the task of the host call running in a frame.
type suspender struct {
	fr *frame
}

// Suspend makes the task's Resume return once the running host call returns.
func (s suspender) Suspend() {
	s.fr.suspend = true
}

// restore carries a snapshot restore to the call of its frame.
type restore struct {
	frame   *frame
	stack   []byte
	results []uint64
}

// Error describes the restore, which a guest call returns until it reaches
// its frame.
func (r *restore) Error() string {
	return "snapshot restore in progress"
}

// unwinder drives a guest's Asyncify exports. The unwound stack lives in a
// region of guest memory reserved past the guest's own pages. Between unwind
// and rewind the stack is held as a copy, so a nested call can reuse the
// region.
type unwinder struct {
	startUnwindFn api.Function
	stopUnwindFn  api.Function
	startRewindFn api.Function
	stopRewindFn  api.Function
	mem           api.Memory
	// base is the offset of the region.
	base uint32
}

// attachUnwinder reserves the unwind region of an Asyncify guest. It returns
// nil when the guest is not transformed with Asyncify.
func attachUnwinder(mod api.Module) (*unwinder, error) {
	// Find the Asyncify exports.
	u := &unwinder{
		startUnwindFn: mod.ExportedFunction("asyncify_start_unwind"),
		stopUnwindFn:  mod.ExportedFunction("asyncify_stop_unwind"),
		startRewindFn: mod.ExportedFunction("asyncify_start_rewind"),
		stopRewindFn:  mod.ExportedFunction("asyncify_stop_rewind"),
		mem:           mod.Memory(),
	}
	if u.startUnwindFn == nil || u.stopUnwindFn == nil || u.startRewindFn == nil || u.stopRewindFn == nil || u.mem == nil {
		return nil, nil
	}

	// Reserve the region.
	pages, ok := u.mem.Grow(unwindPages)
	if !ok {
		return nil, errors.New("reserve the unwind region")
	}
	u.base = pages * pageSize
	u.setHeader(0)
	return u, nil
}

// startUnwind starts unwinding the guest from a host import, into an empty
// region.
func (u *unwinder) startUnwind(ctx context.Context) error {
	u.setHeader(0)
	_, err := u.startUnwindFn.Call(ctx, uint64(u.base))
	return err
}

// stopUnwind ends the unwind once the export returned and returns a copy of
// the unwound stack.
func (u *unwinder) stopUnwind(ctx context.Context) ([]byte, error) {
	// End the unwind.
	if _, err := u.stopUnwindFn.Call(ctx); err != nil {
		return nil, err
	}

	// Find the stack's end, which the guest wrote. Memory past the region
	// belongs to the guest, so an end outside the region is no stack.
	end, ok := u.mem.ReadUint32Le(u.base)
	if !ok || end < u.base+unwindHeader || end > u.base+unwindPages*pageSize {
		return nil, errUnwindBounds
	}

	// Copy the stack out of the region and empty it.
	stack, ok := u.mem.Read(u.base+unwindHeader, end-u.base-unwindHeader)
	if !ok {
		return nil, errUnwindBounds
	}
	stack = slices.Clone(stack)
	u.setHeader(0)
	return stack, nil
}

// startRewind loads an unwound stack and starts rewinding to its import.
func (u *unwinder) startRewind(ctx context.Context, stack []byte) error {
	// Load the stack, which must fit the region.
	if len(stack) > unwindPages*pageSize-unwindHeader || !u.mem.Write(u.base+unwindHeader, stack) {
		return errUnwindBounds
	}
	u.setHeader(uint32(len(stack)))

	// Start the rewind.
	_, err := u.startRewindFn.Call(ctx, uint64(u.base))
	return err
}

// stopRewind ends the rewind at the import the guest unwound from.
func (u *unwinder) stopRewind(ctx context.Context) error {
	_, err := u.stopRewindFn.Call(ctx)
	return err
}

// setHeader writes the Asyncify data header for a stack of used bytes: the
// stack's current end and the region's end.
func (u *unwinder) setHeader(used uint32) {
	u.mem.WriteUint32Le(u.base, u.base+unwindHeader+used)
	u.mem.WriteUint32Le(u.base+4, u.base+unwindPages*pageSize)
}

// _ is a type assertion
var (
	_ engine.Snapshotter  = snapshotter{}
	_ engine.Snapshot     = snapshot{}
	_ engine.TaskSnapshot = snapshot{}
	_ engine.Task         = (*task)(nil)
	_ engine.Suspender    = suspender{}
)
