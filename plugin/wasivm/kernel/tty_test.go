//go:build !js || goscript

package kernel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

func TestVirtualTerminalDiscipline(t *testing.T) {
	// Prepare a kernel whose console is a virtual terminal in cooked mode.
	var out bytes.Buffer
	k := &Kernel{termFD: -1}
	k.console = newTTY(k, true, true)
	k.console.stdout = newOnlcrWriter(k.console, &out)
	in := k.console.in

	// Edit a line with erase and kill, then end it with a carriage return.
	got, eofMarks := in.discipline([]byte("xy\x15ab\x7fc\r"))
	if string(got) != "ac\n" || eofMarks != 0 {
		t.Fatalf("discipline = %q, %d; want %q, 0", got, eofMarks, "ac\n")
	}
	if want := "xy\b \b\b \bab\b \bc\r\n"; out.String() != want {
		t.Fatalf("echo = %q, want %q", out.String(), want)
	}

	// VEOF on an empty line is an end-of-file mark. On a partial line it
	// delivers the line without a newline.
	got, eofMarks = in.discipline([]byte("\x04ab\x04"))
	if string(got) != "ab" || eofMarks != 1 {
		t.Fatalf("discipline = %q, %d; want %q, 1", got, eofMarks, "ab")
	}
}

func TestVirtualTerminalShell(t *testing.T) {
	// Boot the rootfs shell on a virtual terminal fed through a pipe.
	rootfs := rootfsDir(t)
	stdinR, stdinW := io.Pipe()
	var out syncBuffer
	ctx := context.Background()

	// Create the kernel with a virtual terminal console.
	k, err := New(ctx, testRuntime(t, ctx), &Config{
		Stdout:          &out,
		Stderr:          &out,
		Stdin:           stdinR,
		VirtualTerminal: true,
		RootFS:          hostFS(t, rootfs),
		InitPath:        "/bin/sh",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer k.Close(ctx)

	// Boot in the background so the test can type and bound the run.
	runCtx, cancel := context.WithTimeout(ctx, testTimeout(10*time.Second))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- k.Boot(runCtx) }()

	// Type a pipeline with a correction and exit the shell.
	_, _ = stdinW.Write([]byte("echo hellx\x7fo | tr a-z A-Z\rexit\r"))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Boot: %v", err)
		}
	case <-runCtx.Done():
		t.Fatalf("shell did not exit; console = %q", out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte("HELLO\r\n")) {
		t.Fatalf("console = %q, want HELLO", out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte("# ")) {
		t.Fatalf("console = %q, want an interactive prompt", out.String())
	}
}

// TestBootStopsOnCancel checks Boot returns when its context is canceled
// while the shell waits for input.
func TestBootStopsOnCancel(t *testing.T) {
	// Start a kernel on a virtual terminal that never receives input.
	rootfs := rootfsDir(t)
	stdinR, _ := io.Pipe()
	prompted := make(chan struct{})
	prompt := &promptWriter{prompted: prompted}
	ctx := context.Background()
	k, err := New(ctx, testRuntime(t, ctx), &Config{
		Stdout:          prompt,
		Stderr:          prompt,
		Stdin:           stdinR,
		VirtualTerminal: true,
		RootFS:          hostFS(t, rootfs),
		InitPath:        "/bin/sh",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer k.Close(ctx)

	// Boot the root's shell.
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- k.Boot(runCtx) }()

	// Cancel once the shell waits at its prompt. Boot must return.
	select {
	case <-prompted:
	case err := <-done:
		t.Fatalf("Boot returned before the prompt: %v", err)
	case <-time.After(testTimeout(10 * time.Second)):
		t.Fatal("shell printed no prompt")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(testTimeout(10 * time.Second)):
		t.Fatal("Boot did not return after cancel")
	}
}

// promptWriter closes prompted once the output contains a root shell prompt.
type promptWriter struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	prompted chan struct{}
}

// Write records output and signals the first prompt.
func (w *promptWriter) Write(p []byte) (int, error) {
	// Record the output.
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)

	// Signal the first prompt.
	if bytes.Contains(w.buf.Bytes(), []byte("# ")) && w.prompted != nil {
		close(w.prompted)
		w.prompted = nil
	}
	return len(p), nil
}

// syncBuffer is a bytes.Buffer safe for concurrent writes and reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the buffer.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// Bytes returns a copy of the buffered bytes.
func (b *syncBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// String returns the buffered bytes as a string.
func (b *syncBuffer) String() string {
	return string(b.Bytes())
}

// blockedWriter blocks each Write until release closes, after closing
// entered at the first.
type blockedWriter struct {
	entered, release chan struct{}
	once             sync.Once
}

// Write waits for release.
func (w *blockedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

// TestConsoleWriteBlockedHostReleasesLock checks that a console write the
// host stream blocks waits without the kernel lock, that a second write
// queued behind it ends when its context does without writing, and that
// the first, already handed over, returns its bytes as written when its
// context ends, and that a write after close fails.
func TestConsoleWriteBlockedHostReleasesLock(t *testing.T) {
	// Give the console a host stream that blocks.
	p, _ := newMemProcess(4 * wasmPageSize)
	k := p.kernel
	k.console = newTTY(k, false, false)
	host := &blockedWriter{entered: make(chan struct{}), release: make(chan struct{})}
	w := newOnlcrWriter(k.console, host)
	defer w.close()
	defer close(host.release)

	// write runs one console write of a process under the kernel lock.
	type result struct {
		n   int
		err error
	}
	write := func(s string) (context.CancelFunc, chan result) {
		ctx, cancel := context.WithCancel(context.WithValue(context.Background(), processContextKey{}, p))
		done := make(chan result, 1)
		go func() {
			k.mu.Lock()
			n, err := w.writeContext(ctx, []byte(s))
			k.mu.Unlock()
			done <- result{n, err}
		}()
		return cancel, done
	}

	// The first write reaches the stream and blocks there, and a second
	// queues behind it, both without the lock.
	cancelOne, one := write("one")
	<-host.entered
	cancelTwo, two := write("two")
	deadline := time.Now().Add(5 * time.Second)
	for !k.mu.TryLock() {
		if time.Now().After(deadline) {
			t.Fatal("kernel lock held across a blocked console write")
		}
		time.Sleep(time.Millisecond)
	}
	k.mu.Unlock()

	// Ending the queued write returns it unwritten, and ending the first
	// returns its bytes, while the stream still blocks.
	cancelTwo()
	if r := <-two; r.n != 0 || r.err == nil {
		t.Fatalf("queued write = %d, %v; want 0 and an error", r.n, r.err)
	}
	cancelOne()
	if r := <-one; r.n != 3 || r.err != nil {
		t.Fatalf("taken write = %d, %v; want 3, nil", r.n, r.err)
	}

	// Close fails the writes that follow, which the console reports as EIO.
	w.close()
	if n, err := w.writeContext(context.Background(), []byte("three")); n != 0 || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write after close = %d, %v; want 0, os.ErrClosed", n, err)
	}
}
