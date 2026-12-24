//go:build linux

package guest_command

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	"golang.org/x/sys/unix"
)

// newTestTable returns a table that is closed, with its commands reaped, when
// the test ends.
func newTestTable(t *testing.T) *Table {
	// Fail the test when Close cannot end every command.
	t.Helper()
	table := NewTable()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := table.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return table
}

// startShell starts a shell script as an interactive command.
func startShell(t *testing.T, table *Table, id, script string) *job {
	// Start it and return its job.
	t.Helper()
	if _, err := table.StartCommand(t.Context(), &sandbox_command.StartCommandRequest{
		CommandId:   id,
		Argv:        []string{"/bin/sh", "-c", script},
		Interactive: true,
	}); err != nil {
		t.Fatalf("StartCommand(%s): %v", id, err)
	}
	j, err := table.startedJob(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// readToExit follows j from offset and returns its output and exit.
func readToExit(t *testing.T, j *job, offset uint64) (string, *sandbox_command.CommandExited) {
	// Bound the wait so a lost exit fails the test.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Collect the events.
	var out strings.Builder
	var exited *sandbox_command.CommandExited
	if err := j.follow(ctx, offset, func(event *sandbox_command.CommandEvent) error {
		out.Write(event.GetOutput().GetData())
		exited = event.GetExited()
		return nil
	}); err != nil {
		t.Fatalf("follow: %v", err)
	}
	return out.String(), exited
}

// readUntil follows j from the start until its output contains want.
func readUntil(t *testing.T, j *job, want string) string {
	// Bound the wait so missing output fails the test.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Stop following at the wanted output.
	var out strings.Builder
	found := errors.New("found")
	err := j.follow(ctx, 0, func(event *sandbox_command.CommandEvent) error {
		out.Write(event.GetOutput().GetData())
		if strings.Contains(out.String(), want) {
			return found
		}
		return nil
	})
	if err != found {
		t.Fatalf("output %q never contained %q: %v", out.String(), want, err)
	}
	return out.String()
}

// TestCommandOutlivesReader checks that a command runs on after its reader and
// its start call end, and that a later reader resumes at an offset and gets the
// exact exit code.
func TestCommandOutlivesReader(t *testing.T) {
	// Start a command with a call context that ends right after.
	table := newTestTable(t)
	startCtx, endStart := context.WithCancel(t.Context())
	req := &sandbox_command.StartCommandRequest{
		CommandId:   "job",
		Argv:        []string{"/bin/sh", "-c", "echo $GREETING; read line; echo got $line; exit 37"},
		Env:         map[string]string{"GREETING": "hello"},
		Interactive: true,
	}
	if _, err := table.StartCommand(startCtx, req); err != nil {
		t.Fatal(err)
	}
	endStart()
	j, err := table.startedJob(t.Context(), "job")
	if err != nil {
		t.Fatal(err)
	}

	// Drop a reader after the first line, then let the command finish.
	readUntil(t, j, "hello\n")
	if _, err := table.WriteCommandStdin(t.Context(), &sandbox_command.WriteCommandStdinRequest{
		CommandId: "job", Data: []byte("input\n"), Close: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Resume after the first line, then replay everything after the exit.
	if out, exited := readToExit(t, j, uint64(len("hello\n"))); out != "got input\n" || exited.GetExitCode() != 37 || exited.GetCanceled() {
		t.Fatalf("resumed output %q, exit %v", out, exited)
	}
	if out, exited := readToExit(t, j, 0); out != "hello\ngot input\n" || exited.GetExitCode() != 37 {
		t.Fatalf("replayed output %q, exit %v", out, exited)
	}
	if err := j.follow(t.Context(), 1000, nil); !errors.Is(err, sandbox_command.ErrOutputOffset) {
		t.Fatalf("follow past the output = %v", err)
	}

	// Repeat the start: the same request finds the command, another is refused.
	req.MinWorldRevision = 9
	resp, err := table.StartCommand(t.Context(), req)
	if err != nil || resp.GetCommand().GetExited().GetExitCode() != 37 {
		t.Fatalf("repeated start = %v, %v", resp, err)
	}
	req.Argv = []string{"/bin/true"}
	if _, err := table.StartCommand(t.Context(), req); !errors.Is(err, sandbox_command.ErrCommandIDReused) {
		t.Fatalf("start with a used ID = %v", err)
	}
}

// TestStdinOffsets checks that retried input is applied once and that a gap and
// late input are refused.
func TestStdinOffsets(t *testing.T) {
	// Send overlapping, late and missing ranges to a command that echoes them.
	table := newTestTable(t)
	j := startShell(t, table, "cat", "cat")
	for _, write := range []struct {
		// offset, data and closing form the write.
		offset  uint64
		data    string
		closing bool
		// want is the accepted total, or err the refusal.
		want uint64
		err  error
	}{
		{offset: 0, data: "abc", want: 3},
		{offset: 0, data: "abc", want: 3},
		{offset: 1, data: "bcde", want: 5},
		{offset: 6, data: "g", err: sandbox_command.ErrStdinGap},
		{offset: 5, data: "f", closing: true, want: 6},
		{offset: 5, data: "f", closing: true, want: 6},
		{offset: 6, data: "g", err: sandbox_command.ErrStdinClosed},
	} {
		got, err := j.writeStdin(t.Context(), write.offset, []byte(write.data), write.closing)
		if !errors.Is(err, write.err) || err == nil && got != write.want {
			t.Fatalf("write %+v = %d, %v", write, got, err)
		}
	}
	if out, exited := readToExit(t, j, 0); out != "abcdef" || exited.GetExitCode() != 0 {
		t.Fatalf("output %q, exit %v", out, exited)
	}
}

// TestStdinLeavesRequestUnchanged checks that queued input never lands in the
// memory of the start request.
func TestStdinLeavesRequestUnchanged(t *testing.T) {
	// Give the request's input spare capacity that belongs to its caller.
	buf := []byte("abcd")
	j := newJob(&sandbox_command.StartCommandRequest{CommandId: "a", Stdin: buf[:2], Interactive: true}, 1)
	if _, err := j.writeStdin(t.Context(), 2, []byte("xy"), false); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "abcd" || string(j.stdin) != "abxy" {
		t.Fatalf("caller's input %q, queued %q", buf, j.stdin)
	}
}

// TestStdinBackpressure checks that input waits while a command does not read,
// and that ending the call withdraws only that call's input.
func TestStdinBackpressure(t *testing.T) {
	// Fill the pipe and the input buffer of a command that never reads.
	table := newTestTable(t)
	j := startShell(t, table, "idle", "exec sleep 600")
	full := make([]byte, sandbox_command.MaxStdinBytes)
	var accepted uint64
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		got, err := j.writeStdin(ctx, accepted, full, false)
		cancel()
		if err != nil {
			break
		}
		accepted = got
		if accepted > 8*uint64(len(full)) {
			t.Fatal("input was never bounded")
		}
	}

	// The withdrawn call left the accepted total unchanged.
	if got := j.info().GetStdinBytes(); got != accepted {
		t.Fatalf("accepted %d, want %d", got, accepted)
	}
}

// TestCancelExitCodes checks the exact exit of a command that handles SIGTERM,
// one that does not, and one that ignores it.
func TestCancelExitCodes(t *testing.T) {
	table := newTestTable(t)
	for _, test := range []struct {
		// name labels the command.
		name string
		// script prints ready once cancel may be called.
		script string
		// code and signal are the expected exit.
		code, signal int32
	}{
		{name: "handles", script: "trap 'exit 3' TERM; echo ready; while :; do sleep 0.05; done", code: 3},
		{name: "default", script: "echo ready; exec sleep 600", code: 128 + 15, signal: 15},
		{name: "ignores", script: "trap '' TERM; echo ready; while :; do sleep 0.05; done", code: 128 + 9, signal: 9},
	} {
		j := startShell(t, table, test.name, test.script)
		readUntil(t, j, "ready\n")
		j.cancel(300 * time.Millisecond)
		_, exited := readToExit(t, j, 0)
		if exited.GetExitCode() != test.code || exited.GetSignal() != test.signal || !exited.GetCanceled() {
			t.Errorf("%s: exit %v, want code %d signal %d", test.name, exited, test.code, test.signal)
		}
	}
}

// awaitGone fails the test unless process pid ends soon.
func awaitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for unix.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still alive", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestOrphansReaped checks that a command's background processes end with it,
// and that Close ends whole process groups and refuses new commands.
func TestOrphansReaped(t *testing.T) {
	// startOrphan runs script, which prints the PID of its background process.
	table := newTestTable(t)
	startOrphan := func(id, script string) (*job, int) {
		j := startShell(t, table, id, script)
		pid, err := strconv.Atoi(strings.TrimSpace(readUntil(t, j, "\n")))
		if err != nil {
			t.Fatal(err)
		}
		return j, pid
	}

	// A background process that holds the output open ends with its leader.
	exits, pid := startOrphan("exits", "sleep 600 & echo $!; exit 5")
	if _, exited := readToExit(t, exits, 0); exited.GetExitCode() != 5 {
		t.Fatalf("exit %v, want code 5", exited)
	}
	awaitGone(t, pid)

	// Close kills a running command and its background process.
	runs, pid := startOrphan("runs", "trap '' TERM; sleep 600 & echo $!; wait")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := table.Close(ctx); err != nil {
		t.Fatal(err)
	}
	awaitGone(t, pid)
	awaitGone(t, runs.pid)
	if _, exited := readToExit(t, runs, 0); exited.GetExitCode() != 128+9 || !exited.GetCanceled() {
		t.Fatalf("exit after Close %v", exited)
	}
	if _, err := table.StartCommand(t.Context(), &sandbox_command.StartCommandRequest{
		CommandId: "late", Argv: []string{"/bin/true"},
	}); !errors.Is(err, sandbox_command.ErrStopping) {
		t.Fatalf("start after Close = %v", err)
	}
}

// TestTableLimits checks the running limit, that a failed start keeps nothing,
// and that the oldest ended commands are dropped.
func TestTableLimits(t *testing.T) {
	// Refuse one more command than the limit.
	table := newTestTable(t)
	for i := range MaxRunning {
		startShell(t, table, "run-"+strconv.Itoa(i), "exec sleep 600")
	}
	missing := &sandbox_command.StartCommandRequest{CommandId: "missing", Argv: []string{"/no/such/program"}}
	if _, err := table.StartCommand(t.Context(), missing); !errors.Is(err, sandbox_command.ErrTooManyCommands) {
		t.Fatalf("start past the limit = %v", err)
	}

	// End one, then fail a start, which must leave its slot and ID free.
	ended := table.jobs["run-0"]
	ended.kill()
	readToExit(t, ended, 0)
	if _, err := table.StartCommand(t.Context(), missing); err == nil || errors.Is(err, sandbox_command.ErrTooManyCommands) {
		t.Fatalf("start of a missing program = %v", err)
	}
	if _, err := table.startedJob(t.Context(), "missing"); !errors.Is(err, sandbox_command.ErrCommandNotFound) {
		t.Fatalf("lookup of a failed start = %v", err)
	}

	// End enough commands to drop run-0, the first that ended.
	for i := range MaxEnded {
		j := startShell(t, table, "end-"+strconv.Itoa(i), "exit 0")
		readToExit(t, j, 0)
	}
	if _, err := table.startedJob(t.Context(), "run-0"); !errors.Is(err, sandbox_command.ErrCommandNotFound) {
		t.Fatalf("lookup of the oldest ended command = %v", err)
	}
	list, err := table.ListCommands(t.Context(), &sandbox_command.ListCommandsRequest{})
	if err != nil || len(list.GetCommands()) > MaxRunning+MaxEnded {
		t.Fatalf("listed %d commands, %v", len(list.GetCommands()), err)
	}
}

// TestSlowReaderCountsDroppedOutput checks that a reader behind the kept output
// is told exactly how much it missed.
func TestSlowReaderCountsDroppedOutput(t *testing.T) {
	// Write more output than the log keeps.
	table := newTestTable(t)
	const total = maxOutputBytes + 100_000
	j := startShell(t, table, "loud", "head -c "+strconv.Itoa(total)+" /dev/zero; printf end")
	readToExit(t, j, 0)

	// Read from the start: the gap and the kept bytes add up.
	var first *sandbox_command.CommandOutput
	next := uint64(0)
	if err := j.follow(t.Context(), 0, func(event *sandbox_command.CommandEvent) error {
		if out := event.GetOutput(); out != nil {
			if first == nil {
				first = out
			} else if out.GetOffset() != next || out.GetDroppedBytes() != 0 {
				t.Errorf("event at %d dropped %d, want offset %d", out.GetOffset(), out.GetDroppedBytes(), next)
			}
			next = out.GetOffset() + uint64(len(out.GetData()))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := uint64(total + len("end") - maxOutputBytes)
	if first.GetOffset() != want || first.GetDroppedBytes() != want || next != total+uint64(len("end")) {
		t.Fatalf("first event at %d dropped %d, end %d", first.GetOffset(), first.GetDroppedBytes(), next)
	}
}

// TestOutputLog compares the log with a plain buffer over uneven writes.
func TestOutputLog(t *testing.T) {
	var log outputLog
	var all []byte
	for i, size := range []int{1, 70_000, maxOutputBytes - 5, 3, 200_001, 2*maxOutputBytes + 7, 11, 99_999} {
		// Write a chunk whose bytes depend on their position.
		chunk := make([]byte, size)
		for k := range chunk {
			chunk[k] = byte((len(all) + k) % 251)
		}
		log.write(chunk)
		all = append(all, chunk...)

		// Read back the kept window in small steps.
		at := uint64(max(0, len(all)-maxOutputBytes))
		if got, _ := log.read(0, 1); got != at {
			t.Fatalf("write %d: oldest kept byte %d, want %d", i, got, at)
		}
		for at < uint64(len(all)) {
			got, data := log.read(at, maxChunkBytes)
			if got != at || string(data) != string(all[at:at+uint64(len(data))]) {
				t.Fatalf("write %d: wrong bytes at %d", i, at)
			}
			at += uint64(len(data))
		}
	}
}
