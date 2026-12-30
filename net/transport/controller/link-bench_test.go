package transport_controller

import (
	"context"
	"io"
	"strconv"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/sirupsen/logrus"
)

// benchLink is a link whose accepted streams the benchmark supplies.
type benchLink struct {
	*testLink
	// accept carries the streams to accept.
	accept chan stream.Stream
}

// AcceptStream returns the next supplied stream until the link closes.
func (l *benchLink) AcceptStream() (stream.Stream, stream.OpenOpts, error) {
	select {
	case strm := <-l.accept:
		return strm, stream.OpenOpts{}, nil
	case <-l.closed:
		return nil, stream.OpenOpts{}, io.EOF
	}
}

// benchHandler reports each mounted stream it is handed.
type benchHandler struct {
	// handled receives once for each stream.
	handled chan struct{}
}

// HandleMountedStream reports the stream.
func (h *benchHandler) HandleMountedStream(context.Context, link.MountedStream) error {
	h.handled <- struct{}{}
	return nil
}

// BenchmarkAcceptedStream measures an accepted stream from the link to its
// protocol handler while the bus holds link demand for other peers.
func BenchmarkAcceptedStream(b *testing.B) {
	for _, others := range []int{100, 1000} {
		b.Run("others="+strconv.Itoa(others), func(b *testing.B) {
			// Start a running controller and a handler for every stream.
			ctx := b.Context()
			log := logrus.New()
			log.SetOutput(io.Discard)
			le := logrus.NewEntry(log)
			cb, _, err := cbc.NewCoreBus(ctx, le)
			if err != nil {
				b.Fatal(err)
			}
			handler := &benchHandler{handled: make(chan struct{})}
			rel, err := cb.AddController(ctx, &mountedStreamHandlerController{handler: handler}, nil)
			if err != nil {
				b.Fatal(err)
			}
			defer rel()
			info := controller.NewInfo("test", controller.MustParseVersion("0.0.0"), "test")
			c := NewController(le, cb, info, "local-peer", false, nil)
			c.execCtx, c.peerID, c.tpt = ctx, "local-peer", &testTransport{peerID: "local-peer"}

			// Hold demand for the other peers, then for the linked peer.
			hold := func(remote peer.ID) directive.Reference {
				_, ref, err := cb.AddDirective(ctx, link.NewEstablishLinkWithPeer("local-peer", remote), nil)
				if err != nil {
					b.Fatal(err)
				}
				return ref
			}
			for i := range others {
				defer hold(peer.ID("other-" + strconv.Itoa(i))).Release()
			}
			defer hold("remote-peer").Release()

			// Mount the link.
			lnk := &benchLink{testLink: newTestLink("local-peer", "remote-peer"), accept: make(chan stream.Stream)}
			h := c.buildTransportHandler(ctx)
			h.setTransport(c.tpt)
			h.HandleLinkEstablished(lnk)

			// Accept one stream at a time.
			b.ReportAllocs()
			for b.Loop() {
				lnk.accept <- newBlockingMountedStream(protocol.ID("test/bench"))
				<-handler.handled
			}
		})
	}
}

// _ is a type assertion
var (
	_ link.Link                 = (*benchLink)(nil)
	_ link.MountedStreamHandler = (*benchHandler)(nil)
)
