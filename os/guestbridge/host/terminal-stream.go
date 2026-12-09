package host

import (
	"io"
	"slices"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// TerminalStream adapts a bidirectional AttachTerminal starpc stream to
// io.ReadWriteCloser for spacewave/terminal and SandboxRuntime.Attach.
type TerminalStream struct {
	// stream is the active bidirectional AttachTerminal stream.
	stream guestbridge.SRPCGuestBridgeService_AttachTerminalClient
	// sendMtx serializes Send calls on stream.
	sendMtx sync.Mutex
	// readPipe delivers decoded OUTPUT bytes to Read callers without polling.
	readPipe *io.PipeReader
	// writePipe receives decoded OUTPUT bytes from the receive pump.
	writePipe *io.PipeWriter
	// closeOnce ensures Close is idempotent.
	closeOnce sync.Once
	// done closes when the receive pump terminates.
	done chan struct{}
	// mtx guards exitCode and exitRecorded.
	mtx sync.Mutex
	// exitCode holds the terminal process exit code once reported.
	exitCode int32
	// exitRecorded is true after an EXIT frame arrives.
	exitRecorded bool
}

// newTerminalStream starts the background output pump for an already-READY
// AttachTerminal stream.
func newTerminalStream(stream guestbridge.SRPCGuestBridgeService_AttachTerminalClient) *TerminalStream {
	pr, pw := io.Pipe()
	ts := &TerminalStream{
		stream:    stream,
		readPipe:  pr,
		writePipe: pw,
		done:      make(chan struct{}),
		exitCode:  -1,
	}
	go ts.pumpOutput()
	return ts
}

// pumpOutput reads OUTPUT, EXIT, and ERROR frames from stream into readPipe.
func (t *TerminalStream) pumpOutput() {
	defer close(t.done)
	for {
		frame, err := t.stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				_ = t.writePipe.Close()
				return
			}
			_ = t.writePipe.CloseWithError(err)
			return
		}
		switch frame.GetKind() {
		case guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_OUTPUT:
			if len(frame.GetData()) > 0 {
				if _, werr := t.writePipe.Write(frame.GetData()); werr != nil {
					return
				}
			}
		case guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_EXIT:
			t.mtx.Lock()
			t.exitCode = frame.GetExitCode()
			t.exitRecorded = true
			t.mtx.Unlock()
			_ = t.writePipe.Close()
			return
		case guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR:
			_ = t.writePipe.CloseWithError(errors.New(frame.GetErrorMessage()))
			return
		}
	}
}

// Read reads decoded terminal output bytes from the guest PTY.
func (t *TerminalStream) Read(p []byte) (int, error) {
	return t.readPipe.Read(p)
}

// Write sends raw input bytes to the guest PTY.
func (t *TerminalStream) Write(p []byte) (int, error) {
	// Send non-empty input bytes as a serialized INPUT frame.
	if len(p) == 0 {
		return 0, nil
	}
	t.sendMtx.Lock()
	defer t.sendMtx.Unlock()
	if err := t.stream.Send(&guestbridge.TerminalFrame{
		Kind: guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_INPUT,
		Data: slices.Clone(p),
	}); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Resize updates the guest PTY dimensions.
func (t *TerminalStream) Resize(cols, rows uint32) error {
	t.sendMtx.Lock()
	defer t.sendMtx.Unlock()
	return t.stream.Send(&guestbridge.TerminalFrame{
		Kind: guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_RESIZE,
		Cols: cols,
		Rows: rows,
	})
}

// ExitCode returns the guest terminal exit code and whether an EXIT frame has
// arrived.
func (t *TerminalStream) ExitCode() (int32, bool) {
	t.mtx.Lock()
	defer t.mtx.Unlock()
	return t.exitCode, t.exitRecorded
}

// Close requests a clean terminal close and shuts down the stream pipe.
func (t *TerminalStream) Close() error {
	t.closeOnce.Do(func() {
		// Send the terminal CLOSE frame, close send side, and release readPipe.
		t.sendMtx.Lock()
		_ = t.stream.Send(&guestbridge.TerminalFrame{
			Kind: guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE,
		})
		_ = t.stream.CloseSend()
		t.sendMtx.Unlock()
		_ = t.readPipe.Close()
	})
	return nil
}

// _ is a type assertion.
var _ io.ReadWriteCloser = (*TerminalStream)(nil)
