package guest_command

import (
	"context"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
)

const (
	// cancelGrace is how long a canceled command may take to end after SIGTERM
	// before it is killed.
	cancelGrace = 5 * time.Second
	// drainGrace is how long a job reads output after its process group is gone,
	// for a process that left the group and still holds the output open.
	drainGrace = 2 * time.Second
	// maxChunkBytes bounds one read of output and one write of input.
	maxChunkBytes = 32 << 10
)

// job is one supervised command. It owns its process group from the start until
// every process of the group is gone. A caller that waits on a job never
// changes it. Only cancel and kill end it early.
type job struct {
	// req is the start request without its World revision. It is immutable.
	req *sandbox_command.StartCommandRequest
	// seq orders jobs by start. It is immutable.
	seq uint64

	// bcast guards every field below and wakes waiters on each change.
	bcast broadcast.Broadcast
	// pid is the process and process group ID, or 0 before the process starts.
	pid int
	// startedAt is when the process started.
	startedAt time.Time
	// startErr is why the process did not start.
	startErr error
	// exiting means the process exited and its group was killed, so pid may
	// soon belong to another process and must not be signaled.
	exiting bool
	// canceled means cancel or kill was called while the process ran.
	canceled bool
	// killed means kill was called, possibly before the process started.
	killed bool
	// killTimer kills a canceled command that does not end in time.
	killTimer *time.Timer
	// log keeps the latest output.
	log outputLog
	// stdin is the accepted input not written to the process yet.
	stdin []byte
	// stdinBytes counts all accepted input.
	stdinBytes uint64
	// stdinClosed means no more input is accepted.
	stdinClosed bool
	// exited is the final state, or nil before the end. It is set after all
	// output is in log.
	exited *sandbox_command.CommandExited
}

// newJob returns a job for req, which must not change afterwards.
func newJob(req *sandbox_command.StartCommandRequest, seq uint64) *job {
	return &job{
		req:         req,
		seq:         seq,
		stdin:       slices.Clone(req.GetStdin()),
		stdinBytes:  uint64(len(req.GetStdin())),
		stdinClosed: !req.GetInteractive(),
	}
}

// start starts the process and supervises it to its end. It calls onEnd once,
// after every process of the group is gone and before waiters see the exit.
func (j *job) start(onEnd func()) error {
	// Build the command as the leader of its own process group.
	argv := j.req.GetArgv()
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // authorized sandbox command
	cmd.Dir = j.req.GetWorkdir()
	cmd.Env = os.Environ()
	for _, key := range slices.Sorted(maps.Keys(j.req.GetEnv())) {
		cmd.Env = append(cmd.Env, key+"="+j.req.GetEnv()[key])
	}
	AvoidMountDeadlock(cmd)
	cmd.SysProcAttr = newGroupAttr()

	// Send both outputs through one pipe, which keeps their order and lets Wait
	// return at exit while another process still holds the write end.
	pr, pw, err := os.Pipe()
	if err != nil {
		return j.failStart(err)
	}
	cmd.Stdout, cmd.Stderr = pw, pw

	// Give the command an input pipe only when it has input to read.
	var stdin io.WriteCloser
	if j.req.GetInteractive() || len(j.req.GetStdin()) != 0 {
		if stdin, err = cmd.StdinPipe(); err != nil {
			_, _ = pr.Close(), pw.Close()
			return j.failStart(err)
		}
	}

	// Start the process and keep only the read end here.
	err = cmd.Start()
	_ = pw.Close()
	if err != nil {
		_ = pr.Close()
		return j.failStart(err)
	}

	// Publish the process, killing it if kill was called meanwhile.
	pid := cmd.Process.Pid
	j.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// A kill that came before the process existed applies now.
		j.pid = pid
		j.startedAt = time.Now()
		if j.killed {
			j.canceled = true
			killGroup(pid)
		}
		broadcast()
	})

	// Feed input until the process ends; supervise reads the output.
	if stdin != nil {
		go j.feedStdin(stdin)
	}
	go j.supervise(cmd, pid, pr, onEnd)
	return nil
}

// failStart records why the process did not start and returns the error.
func (j *job) failStart(err error) error {
	err = errors.Wrap(err, "sandbox command: start")
	j.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		j.startErr = err
		broadcast()
	})
	return err
}

// supervise reads the output until the process group is gone, calls onEnd, and
// then records the exit.
func (j *job) supervise(cmd *exec.Cmd, pid int, pr *os.File, onEnd func()) {
	// Read output while the process runs.
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		j.drain(pr)
	}()

	// Kill what the exited leader left in its group before reaping the leader,
	// while the group ID still belongs to it.
	awaitExit(pid)
	j.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		j.exiting = true
		killGroup(pid)
	})
	_ = cmd.Wait()
	reapGroup(pid)

	// Read the rest of the output, without waiting on a process that left the
	// group.
	timer := time.NewTimer(drainGrace) //gostyle:timer deadline
	select {
	case <-drained:
	case <-timer.C:
	}
	timer.Stop()
	_ = pr.Close()
	<-drained

	// Record the exit after all output, once the table freed the command's slot,
	// so a caller that sees the exit can start another command.
	onEnd()
	code, sig := exitStatus(cmd.ProcessState)
	j.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Stop the kill timer and drop input the process never read.
		if j.killTimer != nil {
			j.killTimer.Stop()
		}
		j.stdin, j.stdinClosed = nil, true
		j.exited = &sandbox_command.CommandExited{
			ExitCode: code,
			Signal:   sig,
			Canceled: j.canceled,
			EndedAt:  timestamp.Now(),
		}
		broadcast()
	})
}

// drain copies the output pipe into the log until it ends or is closed.
func (j *job) drain(pr *os.File) {
	buf := make([]byte, maxChunkBytes)
	for {
		n, err := pr.Read(buf)
		if n != 0 {
			j.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
				j.log.write(buf[:n])
				broadcast()
			})
		}
		if err != nil {
			return
		}
	}
}

// feedStdin writes accepted input to the process and closes the pipe when the
// input ends or the process stops reading. The process's exit closes the pipe,
// which ends a blocked write.
func (j *job) feedStdin(stdin io.WriteCloser) {
	defer stdin.Close()
	for {
		// Take the next chunk, which stays counted as unread until written.
		var chunk []byte
		var closed bool
		var waitCh <-chan struct{}
		j.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			chunk = j.stdin[:min(len(j.stdin), maxChunkBytes)]
			closed = j.stdinClosed
			waitCh = getWaitCh()
		})
		if len(chunk) == 0 {
			if closed {
				return
			}
			<-waitCh
			continue
		}

		// Write it, then make room for more input, or refuse more input when
		// the process no longer reads.
		_, err := stdin.Write(chunk)
		j.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			if err != nil {
				j.stdin, j.stdinClosed = nil, true
			} else if len(j.stdin) != 0 {
				j.stdin = j.stdin[len(chunk):]
			}
			broadcast()
		})
	}
}

// started reports whether the process started.
func (j *job) started() bool {
	var started bool
	j.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		started = j.pid != 0
	})
	return started
}

// awaitStart waits until the process started or failed to start.
func (j *job) awaitStart(ctx context.Context) error {
	for {
		var started bool
		var startErr error
		var waitCh <-chan struct{}
		j.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			started, startErr = j.pid != 0, j.startErr
			waitCh = getWaitCh()
		})
		if started || startErr != nil {
			return startErr
		}
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-waitCh:
		}
	}
}

// follow sends output from offset, then the exit, and returns after the exit is
// sent. A reader slower than the command misses replaced output, which the
// next event counts.
func (j *job) follow(ctx context.Context, offset uint64, send func(*sandbox_command.CommandEvent) error) error {
	for {
		// Read the next output range, or the exit once all output was sent.
		var total, at uint64
		var data []byte
		var exited *sandbox_command.CommandExited
		var waitCh <-chan struct{}
		j.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			// Take the wait channel with the state it follows.
			total = j.log.total
			at, data = j.log.read(offset, maxChunkBytes)
			exited = j.exited
			waitCh = getWaitCh()
		})
		if offset > total {
			return errors.Wrapf(sandbox_command.ErrOutputOffset, "offset %d, output %d", offset, total)
		}

		// Send it outside the lock, so a slow reader never holds up the command.
		if len(data) != 0 {
			if err := send(&sandbox_command.CommandEvent{Event: &sandbox_command.CommandEvent_Output{
				Output: &sandbox_command.CommandOutput{Offset: at, Data: data, DroppedBytes: at - offset},
			}}); err != nil {
				return err
			}
			offset = at + uint64(len(data))
			continue
		}
		if exited != nil {
			return send(&sandbox_command.CommandEvent{Event: &sandbox_command.CommandEvent_Exited{Exited: exited.CloneVT()}})
		}

		// Wait for more output or the exit.
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-waitCh:
		}
	}
}

// writeStdin accepts the part of data the job does not have yet, waiting while
// its input buffer is full, and returns the count of all accepted input. It
// accepts all of the new part or none of it.
func (j *job) writeStdin(ctx context.Context, offset uint64, data []byte, closing bool) (uint64, error) {
	end := offset + uint64(len(data))
	for {
		// Accept the new part when it fits.
		var accepted uint64
		var done bool
		var err error
		var waitCh <-chan struct{}
		j.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			// Refuse a gap, and new input after the end. A repeat of accepted
			// input succeeds even then.
			accepted = j.stdinBytes
			if offset > accepted {
				err = errors.Wrapf(sandbox_command.ErrStdinGap, "offset %d, accepted %d", offset, accepted)
				return
			}
			if j.stdinClosed {
				if end > accepted {
					err = sandbox_command.ErrStdinClosed
				}
				done = true
				return
			}

			// Wait while the new part does not fit beside unread input.
			fresh := data[min(accepted-offset, uint64(len(data))):]
			if len(j.stdin)+len(fresh) > sandbox_command.MaxStdinBytes {
				waitCh = getWaitCh()
				return
			}
			j.stdin = append(j.stdin, fresh...)
			j.stdinBytes += uint64(len(fresh))
			j.stdinClosed = closing
			accepted, done = j.stdinBytes, true
			broadcast()
		})
		if done || err != nil {
			return accepted, err
		}
		select {
		case <-ctx.Done():
			return 0, context.Canceled
		case <-waitCh:
		}
	}
}

// cancel asks the process group to terminate and kills it after grace. It
// leaves a command that is ending or already canceled as it is.
func (j *job) cancel(grace time.Duration) {
	j.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if j.pid == 0 || j.exiting || j.canceled {
			return
		}
		j.canceled = true
		terminateGroup(j.pid)
		j.killTimer = time.AfterFunc(grace, j.kill) //gostyle:timer deadline
	})
}

// kill kills the process group, or makes start kill it once it runs.
func (j *job) kill() {
	j.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if j.exiting {
			return
		}
		j.killed = true
		if j.pid != 0 {
			j.canceled = true
			killGroup(j.pid)
		}
	})
}

// info describes the job as it is now.
func (j *job) info() *sandbox_command.CommandInfo {
	info := &sandbox_command.CommandInfo{
		CommandId: j.req.GetCommandId(),
		Argv:      slices.Clone(j.req.GetArgv()),
	}
	j.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Read the counters and the status at one moment.
		info.StartedAt = timestamp.New(j.startedAt)
		info.OutputBytes = j.log.total
		info.StdinBytes = j.stdinBytes
		info.Status = &sandbox_command.CommandInfo_Running{Running: &sandbox_command.CommandRunning{}}
		if j.exited != nil {
			info.Status = &sandbox_command.CommandInfo_Exited{Exited: j.exited.CloneVT()}
		}
	})
	return info
}
