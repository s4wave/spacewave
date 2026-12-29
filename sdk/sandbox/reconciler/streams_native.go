//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/sirupsen/logrus"
)

// sandboxStreams serves RPC calls from the Space's writers for one running
// sandbox. Each call has its own Bifrost stream, so a lost stream, link or
// Session transport ends calls only.
type sandboxStreams struct {
	// ctx ends every call when the sandbox stops.
	ctx context.Context
	// le logs refused peers.
	le *logrus.Entry
	// admit authorizes calling peers as writers of the Space.
	admit transport.StreamAdmission
	// protocolID identifies this sandbox's stream protocol.
	protocolID protocol.ID
	// server decodes one call per stream.
	server *srpc.Server
	// mtx guards stopping and active stream admission into wg.
	mtx sync.Mutex
	// stopping prevents new streams from starting during teardown.
	stopping bool
	// wg tracks active serve goroutines so stop drains every stream cleanly.
	wg sync.WaitGroup
}

// startSandboxStreams serves invoker's calls under protocolID on the Session
// transport of peerID, following it when the Session restarts its transport. It
// serves nothing without a Space, whose writers it admits. It returns once the
// handler serves the transport that runs now, if any. The returned function stops
// it and ends the calls in progress.
func startSandboxStreams(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	peerID peer.ID,
	spaceID string,
	protocolID protocol.ID,
	invoker srpc.Invoker,
) func() {
	// Skip a Worker outside a Session or a Space.
	if b == nil || spaceID == "" {
		return func() {}
	}

	// Serve each transport the Session runs, one after another.
	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	s := &sandboxStreams{
		ctx:        runCtx,
		le:         le,
		admit:      transport.SpaceWriters(spaceID),
		protocolID: protocolID,
		server:     srpc.NewServer(invoker),
	}
	ready, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		for runCtx.Err() == nil {
			s.serveTransport(b, peerID, ready)
		}
	}()
	select {
	case <-ready:
	case <-ctx.Done():
	}
	return func() {
		// Block new streams, cancel active ones, and wait for full drain.
		s.mtx.Lock()
		s.stopping = true
		s.mtx.Unlock()
		cancelRun()
		<-done
		s.wg.Wait()
	}
}

// serveTransport waits for the Session's transport and serves its streams until
// the transport stops or the sandbox does. It signals ready, whose buffer holds
// one signal, once it serves a transport or finds none running.
func (s *sandboxStreams) serveTransport(b bus.Bus, peerID peer.ID, ready chan<- struct{}) {
	// Keep only the first signal.
	signalReady := func() {
		select {
		case ready <- struct{}{}:
		default:
		}
	}
	defer signalReady()

	// Wait for a running transport.
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	st, _, ref, err := bus.ExecWaitValue[*transport.SessionTransport](
		ctx,
		b,
		transport.NewLookupSessionTransport(peerID),
		func(isIdle bool, _ []error) (bool, error) {
			if isIdle {
				signalReady()
			}
			return true, nil
		},
		cancel,
		nil,
	)
	if err != nil {
		if ctx.Err() == nil {
			s.le.WithError(err).Warn("look up session transport for sandbox calls failed")
			cancel()
			<-s.ctx.Done()
		}
		return
	}
	defer ref.Release()

	// Serve its streams until it stops. A transport that is already stopping has
	// no bus and is withdrawn next.
	if child := st.GetChildBus(); child != nil {
		release, err := child.AddHandler(&sandboxTransportStreams{s: s, b: child})
		if err != nil {
			s.le.WithError(err).Warn("register sandbox stream handler failed")
		} else {
			defer release()
		}
	}
	signalReady()
	<-ctx.Done()
}

// sandboxTransportStreams accepts the streams of one Session transport.
type sandboxTransportStreams struct {
	// s serves the streams.
	s *sandboxStreams
	// b is the transport's bus.
	b bus.Bus
}

// HandleDirective offers this handler only for its sandbox protocol ID.
func (t *sandboxTransportStreams) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(link.HandleMountedStream)
	if !ok || dir.HandleMountedStreamProtocolID() != t.s.protocolID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{t}), nil)
}

// HandleMountedStream accepts one reliable stream asynchronously.
func (t *sandboxTransportStreams) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	// Reject unreliable streams and refuse new streams once teardown begins.
	if ms.GetOpenOpts().Unreliable {
		return errors.New("sandbox calls require a reliable stream")
	}
	t.s.mtx.Lock()
	if t.s.stopping {
		t.s.mtx.Unlock()
		return errors.New("sandbox stream handler stopped")
	}
	t.s.wg.Add(1)
	t.s.mtx.Unlock()
	go func() {
		defer t.s.wg.Done()
		t.serve(ctx, ms)
	}()
	return nil
}

// serve admits the calling peer and serves its one call. It ends with the
// sandbox, the link, or the peer's right to write to the Space.
func (t *sandboxTransportStreams) serve(linkCtx context.Context, ms link.MountedStream) {
	// Bind the call to both the sandbox run and the mounted link.
	ctx, cancel := context.WithCancel(t.s.ctx)
	defer cancel()
	stopOnLinkEnd := context.AfterFunc(linkCtx, cancel)
	defer stopOnLinkEnd()

	// Authorize the peer before reading its request. A revoked peer has its
	// stream closed, which ends the call's context.
	strm, err := t.s.admit(ctx, t.b, ms)
	if strm != nil {
		stopClose := context.AfterFunc(ctx, func() { _ = strm.Close() })
		defer func() {
			if stopClose() {
				_ = strm.Close()
			}
		}()
	}
	if err != nil {
		if ctx.Err() == nil {
			t.s.le.WithError(err).WithField("remote-peer", ms.GetPeerID()).Warn("sandbox peer refused")
		}
		return
	}

	// Hold the link while the call runs.
	_, linkRef, err := t.b.AddDirective(ctx, link.NewEstablishLinkWithPeer(ms.GetLink().GetLocalPeer(), ms.GetPeerID()), nil)
	if err != nil {
		t.s.le.WithError(err).Warn("hold link for sandbox call failed")
		return
	}
	defer linkRef.Release()
	t.s.server.HandleStream(ctx, strm)
}

// _ is a type assertion.
var (
	_ directive.Handler         = (*sandboxTransportStreams)(nil)
	_ link.MountedStreamHandler = (*sandboxTransportStreams)(nil)
)
