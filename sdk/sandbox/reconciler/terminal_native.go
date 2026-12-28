//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"
	"io"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
	"github.com/sirupsen/logrus"
)

// terminalResizer is implemented by PTY streams that support dynamic resize.
type terminalResizer interface {
	// Resize updates the PTY window dimensions.
	Resize(cols, rows uint32) error
}

// terminalExitReporter is implemented by PTY streams that report process exit codes.
type terminalExitReporter interface {
	// ExitCode reports the process exit code once the process exits.
	ExitCode() (int32, bool)
}

// sandboxTerminalHandler serves on-demand ATTACHMENT_KIND_TERMINAL Bifrost
// streams for one running sandbox instance.
type sandboxTerminalHandler struct {
	// ctx ends every active terminal stream when the sandbox stops.
	ctx context.Context
	// le logs terminal attachment failures.
	le *logrus.Entry
	// b is the Device Session's Bifrost transport bus.
	b bus.Bus
	// admit authorizes incoming viewer peers.
	admit transport.StreamAdmission
	// protocolID identifies this sandbox's terminal stream protocol.
	protocolID protocol.ID
	// objKey identifies the sandbox World object.
	objKey string
	// rt is the owning SandboxRuntime adapter.
	rt forge_sandbox.SandboxRuntime
	// runtimeID identifies the running instance inside rt.
	runtimeID string
}

// startSandboxTerminalHandler registers an on-demand terminal stream handler on
// the Device Session's Bifrost transport bus for peerID.
func startSandboxTerminalHandler(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	peerID peer.ID,
	spaceID string,
	objKey string,
	rt forge_sandbox.SandboxRuntime,
	runtimeID string,
) func() {
	// Skip bus registration in unit tests without a Session bus or runtime.
	if b == nil || rt == nil {
		return func() {}
	}
	transportBus, releaseTransport, err := transport.ResolveSessionBus(ctx, b, peerID, nil)
	if err != nil {
		le.WithError(err).WithField("sandbox", objKey).Warn("resolve session bus for sandbox terminal failed")
		return func() {}
	}

	// Register the stream handler on the Session bus with Space writer admission.
	admit := transport.AuthorizeAccountSessionPeer
	if spaceID != "" {
		admit = transport.SpaceWriters(spaceID)
	}
	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	h := &sandboxTerminalHandler{
		ctx:        runCtx,
		le:         le.WithField("sandbox", objKey),
		b:          transportBus,
		admit:      admit,
		protocolID: s4wave_sandbox.TerminalProtocolID(objKey),
		objKey:     objKey,
		rt:         rt,
		runtimeID:  runtimeID,
	}
	releaseHandler, err := transportBus.AddHandler(h)
	if err != nil {
		cancelRun()
		releaseTransport()
		le.WithError(err).WithField("sandbox", objKey).Warn("register sandbox terminal handler failed")
		return func() {}
	}
	return func() {
		releaseHandler()
		cancelRun()
		releaseTransport()
	}
}

// HandleDirective offers this terminal handler only for its sandbox protocol ID.
func (h *sandboxTerminalHandler) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(link.HandleMountedStream)
	if !ok || dir.HandleMountedStreamProtocolID() != h.protocolID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{h}), nil)
}

// HandleMountedStream accepts one reliable terminal stream asynchronously.
func (h *sandboxTerminalHandler) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	if ms.GetOpenOpts().Unreliable {
		return errors.New("sandbox terminal requires a reliable stream")
	}
	go h.serve(ctx, ms)
	return nil
}

// serve admits one viewer, attaches an on-demand PTY from the sandbox runtime,
// and relays TerminalFrame packets until the shell or viewer closes.
func (h *sandboxTerminalHandler) serve(linkCtx context.Context, ms link.MountedStream) {
	// Bind stream lifetime to both the sandbox run and the mounted link.
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	stopOnLinkEnd := context.AfterFunc(linkCtx, cancel)
	defer stopOnLinkEnd()

	// Authorize the viewer before touching the sandbox runtime.
	strm, err := h.admit(ctx, h.b, ms)
	stopClose := context.AfterFunc(ctx, func() { _ = strm.Close() })
	defer func() {
		if stopClose() {
			_ = strm.Close()
		}
	}()
	if err != nil {
		if ctx.Err() == nil {
			h.le.WithError(err).WithField("remote-peer", ms.GetPeerID()).Warn("sandbox terminal peer refused")
		}
		return
	}

	// Wrap the admitted stream in packet framing with serialized sends.
	frameSession := stream_packet.NewSession(strm, s4wave_sandbox.MaxTerminalFrameSize)
	var sendMtx sync.Mutex
	sendFrame := func(frame *s4wave_terminal.TerminalFrame) error {
		sendMtx.Lock()
		defer sendMtx.Unlock()
		return frameSession.SendMsg(frame)
	}

	// Read the opening frame before attaching the guest PTY.
	openFrame := &s4wave_terminal.TerminalFrame{}
	if err := frameSession.RecvMsg(openFrame); err != nil {
		return
	}

	// Attach a fresh interactive PTY on demand for this viewer session.
	sess, err := h.rt.Attach(ctx, h.runtimeID, &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_TERMINAL,
		Name: h.objKey,
	})
	if err != nil {
		_ = sendFrame(&s4wave_terminal.TerminalFrame{
			Kind:  s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR,
			Error: err.Error(),
		})
		return
	}
	if sess == nil || sess.Stream == nil {
		_ = sendFrame(&s4wave_terminal.TerminalFrame{
			Kind:  s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR,
			Error: "sandbox runtime returned no terminal stream",
		})
		return
	}
	defer func() {
		_ = sess.Stream.Close()
		if sess.CloseAttachment != nil {
			_ = sess.CloseAttachment()
		}
	}()

	// Apply any initial dimensions carried on OPEN or RESIZE, then report READY.
	if openFrame.GetCols() > 0 && openFrame.GetRows() > 0 {
		if resizer, ok := sess.Stream.(terminalResizer); ok {
			_ = resizer.Resize(openFrame.GetCols(), openFrame.GetRows())
		}
	}
	if err := sendFrame(&s4wave_terminal.TerminalFrame{
		Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_READY,
	}); err != nil {
		return
	}

	// Pump PTY output to the viewer and viewer input/resize/close to the PTY.
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 32*1024)
		for {
			n, rerr := sess.Stream.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				if serr := sendFrame(&s4wave_terminal.TerminalFrame{
					Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OUTPUT,
					Data: chunk,
				}); serr != nil {
					cancel()
					return
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					var exitCode int32
					if reporter, ok := sess.Stream.(terminalExitReporter); ok {
						if code, recorded := reporter.ExitCode(); recorded {
							exitCode = code
						}
					}
					_ = sendFrame(&s4wave_terminal.TerminalFrame{
						Kind:     s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_EXIT,
						ExitCode: exitCode,
					})
				} else if ctx.Err() == nil {
					_ = sendFrame(&s4wave_terminal.TerminalFrame{
						Kind:  s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR,
						Error: rerr.Error(),
					})
				}
				cancel()
				return
			}
		}
	}()

	// Close the PTY and wait for the output pump when the receive loop exits.
	defer func() {
		_ = sess.Stream.Close()
		cancel()
		<-done
	}()

	// Dispatch incoming viewer input, resize, and close frames to the PTY.
	for {
		frame := &s4wave_terminal.TerminalFrame{}
		if err := frameSession.RecvMsg(frame); err != nil {
			return
		}
		switch frame.GetKind() {
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_INPUT:
			if len(frame.GetData()) > 0 {
				if _, werr := sess.Stream.Write(frame.GetData()); werr != nil {
					return
				}
			}
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_RESIZE:
			if frame.GetCols() > 0 && frame.GetRows() > 0 {
				if resizer, ok := sess.Stream.(terminalResizer); ok {
					_ = resizer.Resize(frame.GetCols(), frame.GetRows())
				}
			}
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE:
			return
		}
	}
}

// _ is a type assertion.
var (
	_ directive.Handler         = (*sandboxTerminalHandler)(nil)
	_ link.MountedStreamHandler = (*sandboxTerminalHandler)(nil)
)
