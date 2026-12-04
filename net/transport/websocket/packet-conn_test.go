package websocket

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	gowebsocket "github.com/aperturerobotics/go-websocket"
	"github.com/pkg/errors"
)

// TestIsCleanReadClose checks normal closures and protocol failures.
func TestIsCleanReadClose(t *testing.T) {
	t.Run("going away", func(t *testing.T) {
		err := errors.Wrap(gowebsocket.CloseError{
			Code: gowebsocket.StatusGoingAway,
		}, "failed to get reader")
		if !isCleanReadClose(err) {
			t.Fatal("expected StatusGoingAway to be clean")
		}
	})

	t.Run("normal closure", func(t *testing.T) {
		err := errors.Wrap(gowebsocket.CloseError{
			Code: gowebsocket.StatusNormalClosure,
		}, "failed to get reader")
		if !isCleanReadClose(err) {
			t.Fatal("expected StatusNormalClosure to be clean")
		}
	})

	t.Run("existing eof classifications", func(t *testing.T) {
		for _, err := range []error{context.Canceled, io.EOF} {
			if !isCleanReadClose(err) {
				t.Fatalf("expected %v to be clean", err)
			}
		}
	})

	t.Run("protocol error", func(t *testing.T) {
		err := errors.Wrap(gowebsocket.CloseError{
			Code: gowebsocket.StatusProtocolError,
		}, "failed to get reader")
		if isCleanReadClose(err) {
			t.Fatal("expected StatusProtocolError to remain exceptional")
		}
	})
}

// TestPacketConnConcurrentDeadlines checks that independent QUIC shutdown paths
// can replace both deadlines concurrently without racing.
func TestPacketConnConcurrentDeadlines(t *testing.T) {
	// Deadline publication needs no WebSocket backend or network I/O.
	conn := NewPacketConn(t.Context(), nil, nil, nil)
	setters := []func(time.Time) error{conn.SetDeadline, conn.SetReadDeadline, conn.SetWriteDeadline}
	start := make(chan struct{})
	done := make(chan error, len(setters))

	// Release competing setters together, including clearing each deadline.
	for _, set := range setters {
		go func() {
			<-start
			for range 1000 {
				if err := set(time.Now().Add(time.Hour)); err != nil {
					done <- err
					return
				}
				if err := set(time.Time{}); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	close(start)

	// Join all setters before the test releases the connection state.
	for range setters {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent deadline setters did not return")
		}
	}
}

// BenchmarkPacketConnDeadlines measures deadline publication without network I/O.
func BenchmarkPacketConnDeadlines(b *testing.B) {
	// Compare disabling deadlines with publishing a future snapshot.
	for _, tc := range []struct {
		// name identifies the publication state.
		name string
		// deadline is zero or a future deadline.
		deadline time.Time
	}{{"clear", time.Time{}}, {"future", time.Now().Add(time.Hour)}} {
		b.Run(tc.name, func(b *testing.B) {
			// Deadline publication does not call the absent WebSocket backend.
			conn := NewPacketConn(b.Context(), nil, nil, nil)
			b.ReportAllocs()
			for b.Loop() {
				if err := conn.SetDeadline(tc.deadline); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// dialPacketPair connects a client PacketConn to a test server WebSocket that
// runs serve and then closes normally.
func dialPacketPair(tb testing.TB, serve func(ctx context.Context, ws *gowebsocket.Conn) error) *PacketConn {
	tb.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := gowebsocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		if err := serve(r.Context(), ws); err != nil {
			return
		}
		_ = ws.Close(gowebsocket.StatusNormalClosure, "")
	}))
	tb.Cleanup(srv.Close)

	ws, _, err := gowebsocket.Dial(tb.Context(), strings.Replace(srv.URL, "http:", "ws:", 1), nil)
	if err != nil {
		tb.Fatal(err)
	}
	ws.SetReadLimit(1 << 20)
	tb.Cleanup(func() { _ = ws.CloseNow() })
	return NewPacketConn(tb.Context(), ws, nil, nil)
}

// TestPacketConnReadFromShortBuffer checks that a message longer than the
// caller's buffer returns len(p) with io.ErrShortBuffer and leaves the next
// read at the following packet boundary.
func TestPacketConnReadFromShortBuffer(t *testing.T) {
	sent := [][]byte{
		bytes.Repeat([]byte{1}, 1200),
		bytes.Repeat([]byte{2}, 3000),
		bytes.Repeat([]byte{3}, 5),
	}
	conn := dialPacketPair(t, func(ctx context.Context, ws *gowebsocket.Conn) error {
		for _, msg := range sent {
			if err := ws.Write(ctx, gowebsocket.MessageBinary, msg); err != nil {
				return err
			}
		}
		return nil
	})

	buf := make([]byte, 1500)
	for i, want := range []struct {
		n   int
		err error
	}{{1200, nil}, {1500, io.ErrShortBuffer}, {5, nil}, {0, io.EOF}} {
		n, _, err := conn.ReadFrom(buf)
		if n != want.n || !errors.Is(err, want.err) {
			t.Fatalf("read %d: got (%d, %v), want (%d, %v)", i, n, err, want.n, want.err)
		}
		if i < len(sent) && !bytes.Equal(buf[:n], sent[i][:n]) {
			t.Fatalf("read %d: payload differs from message %d", i, i)
		}
	}
}

// TestPacketConnPendingReadDeadline checks that deadlines set after a read
// begins apply to it: clearing and extending one keeps the read waiting for its
// packet, and moving one to the past ends the read with os.ErrDeadlineExceeded.
func TestPacketConnPendingReadDeadline(t *testing.T) {
	send := make(chan struct{})
	conn := dialPacketPair(t, func(ctx context.Context, ws *gowebsocket.Conn) error {
		<-send
		if err := ws.Write(ctx, gowebsocket.MessageBinary, []byte("late")); err != nil {
			return err
		}
		// Hold the connection open for the expiring read.
		_, _, err := ws.Read(ctx)
		return err
	})
	read := func() <-chan error {
		done := make(chan error, 1)
		go func() {
			buf := make([]byte, 16)
			n, _, err := conn.ReadFrom(buf)
			if err == nil && string(buf[:n]) != "late" {
				err = errors.Errorf("read %q", buf[:n])
			}
			done <- err
		}()
		return done
	}
	pending := func(done <-chan error, wait time.Duration) {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("read returned before its packet: %v", err)
		case <-time.After(wait):
		}
	}
	result := func(done <-chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("pending read did not return")
			return nil
		}
	}

	// Clear, then extend, a short deadline while the read waits.
	if err := conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	done := read()
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	pending(done, 200*time.Millisecond)
	if err := conn.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	pending(done, 200*time.Millisecond)
	close(send)
	if err := result(done); err != nil {
		t.Fatal(err)
	}

	// Expire the deadline while the next read waits.
	done = read()
	pending(done, 50*time.Millisecond)
	if err := conn.SetReadDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := result(done); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expired read returned %v, want os.ErrDeadlineExceeded", err)
	}
}

// BenchmarkPacketConnRead compares reading QUIC-sized packets into the
// caller's buffer with reading each one as a complete message.
func BenchmarkPacketConnRead(b *testing.B) {
	pkt := bytes.Repeat([]byte{7}, 1350)
	for _, tc := range []struct {
		// name identifies the receive path.
		name string
		// read receives one packet.
		read func(conn *PacketConn, buf []byte) error
	}{
		{"read-from", func(conn *PacketConn, buf []byte) error {
			_, _, err := conn.ReadFrom(buf)
			return err
		}},
		{"read-message", func(conn *PacketConn, buf []byte) error {
			data, err := conn.ReadMessage()
			copy(buf, data)
			return err
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			stop := make(chan struct{})
			conn := dialPacketPair(b, func(ctx context.Context, ws *gowebsocket.Conn) error {
				for {
					select {
					case <-stop:
						return nil
					default:
					}
					if err := ws.Write(ctx, gowebsocket.MessageBinary, pkt); err != nil {
						return err
					}
				}
			})
			defer close(stop)
			buf := make([]byte, 1500)
			b.SetBytes(int64(len(pkt)))
			b.ReportAllocs()
			for b.Loop() {
				if err := tc.read(conn, buf); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
