// Package guest_command supervises the commands of one sandbox. It runs inside
// the sandbox, so commands outlive the calls and connections that use them.
package guest_command

import (
	"cmp"
	"context"
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
)

const (
	// MaxRunning is how many commands one sandbox runs at a time.
	MaxRunning = 64
	// MaxEnded is how many ended commands stay readable. A command ID is
	// forgotten once this many later commands ended.
	MaxEnded = 32
)

// Table implements CommandService. It keeps at most MaxRunning running and
// MaxEnded ended commands, each with a bounded output log and input buffer.
type Table struct {
	// bcast guards every field below and wakes Close as commands end.
	bcast broadcast.Broadcast
	// closed means Close was called and no command may start.
	closed bool
	// seq is the sequence number of the last command.
	seq uint64
	// jobs maps each command ID to its running or kept command.
	jobs map[string]*job
	// ended lists the kept commands that ended, oldest end first.
	ended []*job
}

// NewTable constructs an empty command table.
func NewTable() *Table {
	return &Table{jobs: make(map[string]*job)}
}

// StartCommand starts a command, or returns the one an equal request started.
// A start that began completes even when ctx ends.
func (t *Table) StartCommand(ctx context.Context, req *sandbox_command.StartCommandRequest) (*sandbox_command.StartCommandResponse, error) {
	// Validate the request and drop the revision its Device already waited for.
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if err := checkPlatform(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, context.Canceled
	}
	want := req.CloneVT()
	want.MinWorldRevision = 0

	// Find the command, or reserve its ID before starting it.
	var j *job
	var found bool
	var err error
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if j, found = t.jobs[want.GetCommandId()]; found {
			return
		}
		switch {
		case t.closed:
			err = sandbox_command.ErrStopping
		case t.lockedRunning() >= MaxRunning:
			err = sandbox_command.ErrTooManyCommands
		default:
			t.seq++
			j = newJob(want, t.seq)
			t.jobs[want.GetCommandId()] = j
		}
	})
	if err != nil {
		return nil, err
	}

	// Answer a repeated start with the command it started.
	if found {
		if !j.req.EqualVT(want) {
			return nil, sandbox_command.ErrCommandIDReused
		}
		if err := j.awaitStart(ctx); err != nil {
			return nil, err
		}
		return &sandbox_command.StartCommandResponse{Command: j.info()}, nil
	}

	// Start the process and supervise it until its group is gone.
	if err := j.start(func() { t.retire(j) }); err != nil {
		t.forget(j)
		return nil, err
	}
	return &sandbox_command.StartCommandResponse{Command: j.info()}, nil
}

// AwaitCommand streams a command's output from the requested offset, then its
// exit.
func (t *Table) AwaitCommand(req *sandbox_command.AwaitCommandRequest, strm sandbox_command.SRPCCommandService_AwaitCommandStream) error {
	j, err := t.startedJob(strm.Context(), req.GetCommandId())
	if err != nil {
		return err
	}
	return j.follow(strm.Context(), req.GetOutputOffset(), strm.Send)
}

// WriteCommandStdin queues input for an interactive command.
func (t *Table) WriteCommandStdin(ctx context.Context, req *sandbox_command.WriteCommandStdinRequest) (*sandbox_command.WriteCommandStdinResponse, error) {
	// Find the command the bounded input is for.
	if err := req.Validate(); err != nil {
		return nil, err
	}
	j, err := t.startedJob(ctx, req.GetCommandId())
	if err != nil {
		return nil, err
	}

	// Queue the input the command does not have yet.
	accepted, err := j.writeStdin(ctx, req.GetOffset(), req.GetData(), req.GetClose())
	if err != nil {
		return nil, err
	}
	return &sandbox_command.WriteCommandStdinResponse{StdinBytes: accepted}, nil
}

// CancelCommand asks a command's process group to end.
func (t *Table) CancelCommand(ctx context.Context, req *sandbox_command.CancelCommandRequest) (*sandbox_command.CancelCommandResponse, error) {
	// Canceling a command that already ended only describes it.
	j, err := t.startedJob(ctx, req.GetCommandId())
	if err != nil {
		return nil, err
	}
	j.cancel(cancelGrace)
	return &sandbox_command.CancelCommandResponse{Command: j.info()}, nil
}

// ListCommands lists the started commands the table keeps, oldest start first.
func (t *Table) ListCommands(context.Context, *sandbox_command.ListCommandsRequest) (*sandbox_command.ListCommandsResponse, error) {
	// Snapshot the commands in start order.
	jobs := t.snapshot()
	slices.SortFunc(jobs, func(a, b *job) int { return cmp.Compare(a.seq, b.seq) })

	// Describe each one whose process started.
	out := &sandbox_command.ListCommandsResponse{Commands: make([]*sandbox_command.CommandInfo, 0, len(jobs))}
	for _, j := range jobs {
		if j.started() {
			out.Commands = append(out.Commands, j.info())
		}
	}
	return out, nil
}

// Close refuses new commands, kills every running one and waits until all of
// their processes are reaped or ctx ends. Ended commands stay readable.
func (t *Table) Close(ctx context.Context) error {
	// Refuse new commands before listing the running ones.
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		t.closed = true
	})
	for _, j := range t.snapshot() {
		j.kill()
	}

	// Wait until every command ended.
	for {
		var running int
		var waitCh <-chan struct{}
		t.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			running = t.lockedRunning()
			waitCh = getWaitCh()
		})
		if running == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Errorf("sandbox command: %d commands still running after kill", running)
		case <-waitCh:
		}
	}
}

// lockedRunning counts the commands that have not ended, starting ones
// included. The caller holds bcast.
func (t *Table) lockedRunning() int {
	return len(t.jobs) - len(t.ended)
}

// snapshot returns the commands in no particular order.
func (t *Table) snapshot() []*job {
	var jobs []*job
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		jobs = make([]*job, 0, len(t.jobs))
		for _, j := range t.jobs {
			jobs = append(jobs, j)
		}
	})
	return jobs
}

// startedJob returns the command with the ID once its process started.
func (t *Table) startedJob(ctx context.Context, id string) (*job, error) {
	// Look up the command.
	var j *job
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		j = t.jobs[id]
	})
	if j == nil {
		return nil, errors.Wrapf(sandbox_command.ErrCommandNotFound, "%q", id)
	}

	// Wait for a start in progress.
	if err := j.awaitStart(ctx); err != nil {
		return nil, err
	}
	return j, nil
}

// forget drops a command whose process did not start.
func (t *Table) forget(j *job) {
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		delete(t.jobs, j.req.GetCommandId())
		broadcast()
	})
}

// retire keeps an ended command readable and drops the oldest beyond MaxEnded.
func (t *Table) retire(j *job) {
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		t.ended = append(t.ended, j)
		if len(t.ended) > MaxEnded {
			delete(t.jobs, t.ended[0].req.GetCommandId())
			t.ended = slices.Delete(t.ended, 0, 1)
		}
		broadcast()
	})
}

// _ is a type assertion
var _ sandbox_command.SRPCCommandServiceServer = (*Table)(nil)
