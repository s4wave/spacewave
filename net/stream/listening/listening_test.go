package stream_listening

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/sirupsen/logrus"
)

// pipeLink is a mounted link that opens in-memory streams.
type pipeLink struct {
	link.MountedLink

	// remote receives the remote end of each opened stream.
	remote chan net.Conn
}

// GetLinkUUID returns a fixed link ID.
func (*pipeLink) GetLinkUUID() uint64 { return 1 }

// HandleDirective resolves a link to any peer with this link.
func (l *pipeLink) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if _, ok := di.GetDirective().(link.EstablishLinkWithPeer); !ok {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]link.MountedLink{l}), nil)
}

// OpenMountedStream opens an in-memory stream.
func (l *pipeLink) OpenMountedStream(context.Context, protocol.ID, stream.OpenOpts) (link.MountedStream, error) {
	local, remote := net.Pipe()
	l.remote <- remote
	return &pipeStream{strm: local}, nil
}

// pipeStream is a mounted stream of a pipeLink.
type pipeStream struct {
	link.MountedStream

	// strm is the local end of the stream.
	strm net.Conn
}

// GetStream returns the local end of the stream.
func (s *pipeStream) GetStream() stream.Stream { return s.strm }

// TestStopClosesProxiedConns checks that stopping the controller closes the
// connections it forwards, and not only its listener.
func TestStopClosesProxiedConns(t *testing.T) {
	// Forward connections on a free address to a peer over in-memory streams.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	ln.Close()
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(t.Context(), le)
	if err != nil {
		t.Fatal(err)
	}
	lnk := &pipeLink{remote: make(chan net.Conn, 1)}
	rel, err := b.AddHandler(lnk)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	remotePeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctrl, err := NewController(le, &Config{
		RemotePeerId:    remotePeer.GetPeerID().String(),
		ProtocolId:      "test/protocol",
		ListenMultiaddr: "/ip4/127.0.0.1/tcp/" + strconv.Itoa(addr.Port),
	}, b)
	if err != nil {
		t.Fatal(err)
	}

	// Run the controller and connect once it listens.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ctrl.Execute(ctx)
	}()
	var conn net.Conn
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if conn, err = net.Dial("tcp", addr.String()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	defer conn.Close()

	// Pass a byte through, which shows the proxy is running.
	remote := <-lnk.remote
	defer remote.Close()
	if _, err := conn.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	if _, err := io.ReadFull(remote, buf); err != nil {
		t.Fatal(err)
	}

	// Stop the controller, which ends both sides.
	cancel()
	<-done
	for name, c := range map[string]net.Conn{"connection": conn, "stream": remote} {
		err := c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err == nil {
			_, err = c.Read(buf)
		}
		if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("the forwarded %s is still open: %v", name, err)
		}
	}
}
