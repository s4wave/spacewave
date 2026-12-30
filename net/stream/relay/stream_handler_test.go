//go:build !tinygo

package stream_relay

import (
	"context"
	"io"
	"testing"
	"testing/synctest"
	"time"

	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/sirupsen/logrus"
)

// relayLink is a mounted link that opens one prepared stream.
type relayLink struct {
	link.MountedLink
	// remotePeer is the peer at the far end.
	remotePeer peer.ID
	// strm is the near end of the opened stream.
	strm stream.Stream
}

// GetLinkUUID returns a fixed link ID.
func (l *relayLink) GetLinkUUID() uint64 { return 1 }

// GetLocalPeer returns the relaying peer.
func (l *relayLink) GetLocalPeer() peer.ID { return "relay" }

// GetRemotePeer returns the peer at the far end.
func (l *relayLink) GetRemotePeer() peer.ID { return l.remotePeer }

// OpenMountedStream returns the prepared stream.
func (l *relayLink) OpenMountedStream(context.Context, protocol.ID, stream.OpenOpts) (link.MountedStream, error) {
	return &relayStream{lnk: l}, nil
}

// relayStream is the mounted stream of a relayLink.
type relayStream struct {
	link.MountedStream
	// lnk carries the stream.
	lnk *relayLink
}

// GetStream returns the prepared stream.
func (s *relayStream) GetStream() stream.Stream { return s.lnk.strm }

// GetOpenOpts returns the default options.
func (s *relayStream) GetOpenOpts() stream.OpenOpts { return stream.OpenOpts{} }

// GetPeerID returns the peer at the far end.
func (s *relayStream) GetPeerID() peer.ID { return s.lnk.remotePeer }

// GetLink returns the link that carries the stream.
func (s *relayStream) GetLink() link.MountedLink { return s.lnk }

// TestRelayHoldsTargetLink relays a stream for longer than an unused link
// stays open, and checks that the target link lasts exactly as long as the
// relayed stream.
func TestRelayHoldsTargetLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Offer a target link that closes with its demand, as a transport does.
		le := logrus.NewEntry(logrus.New())
		b, _, err := cbc.NewCoreBus(t.Context(), le)
		if err != nil {
			t.Fatal(err)
		}
		out, target := stream.NewPipe(1024)
		var demandEnded bool
		rel, err := b.AddHandler(directive.NewFuncHandler(
			func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
				dir, ok := di.GetDirective().(link.EstablishLinkWithPeer)
				if !ok || dir.EstablishLinkTargetPeerId() != "target" {
					return nil, nil
				}
				di.AddDisposeCallback(func() {
					demandEnded = true
					_ = out.Close()
				})
				vals := []link.MountedLink{&relayLink{remotePeer: "target", strm: out}}
				return directive.R(directive.NewValueResolver(vals), nil)
			},
		))
		if err != nil {
			t.Fatal(err)
		}
		defer rel()

		// Relay a stream from the source peer.
		source, in := stream.NewPipe(1024)
		h, err := NewMountedStreamHandler(le, b, "target", "test/target")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.HandleMountedStream(t.Context(), &relayStream{lnk: &relayLink{remotePeer: "source", strm: in}}); err != nil {
			t.Fatal(err)
		}

		// The relayed stream still carries data after an hour.
		time.Sleep(time.Hour)
		if _, err := source.Write([]byte("late")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(target, buf); err != nil || string(buf) != "late" {
			t.Fatalf("target read %q: %v", buf, err)
		}

		// The target link is let go once the source ends.
		_ = source.Close()
		time.Sleep(time.Minute)
		synctest.Wait()
		if !demandEnded {
			t.Fatal("target link was held after the relayed stream ended")
		}
	})
}
