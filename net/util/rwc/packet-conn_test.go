package rwc

import (
	"context"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/deadline"
)

// TestPacketConn tests the packet conn.
func TestPacketConn(t *testing.T) {
	// Prepare the connection test context.
	ctx := context.Background()

	// Create the first peer for the local connection address.
	peer1, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Create the second peer for the remote connection address.
	peer2, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Connect the peer addresses with an in-memory stream pair.
	a1, a2 := peer.NewNetAddr(peer1.GetPeerID()), peer.NewNetAddr(peer2.GetPeerID())
	c1, c2 := net.Pipe()

	// Wrap both stream ends with bounded packet connections.
	maxPacketSize := uint32(1500)
	pc1 := NewPacketConn(ctx, c1, a1, a2, maxPacketSize, 10)
	pc2 := NewPacketConn(ctx, c2, a2, a1, maxPacketSize, 10)

	// Send the test payload and require a complete write.
	data := []byte("testing 1234")
	n, err := pc1.WriteTo(data, pc2.LocalAddr())
	if err == nil && n != len(data) {
		err = errors.Errorf("expected to write %d but wrote %d", len(data), n)
	}
	if err != nil {
		t.Fatal(err.Error())
	}

	// Receive the payload through the remote connection.
	outData := make([]byte, len(data)*2)
	on, oa, err := pc2.ReadFrom(outData)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify that the received payload has the expected length.
	outData = outData[:on]
	if on != len(data) {
		t.Fatalf(
			"length incorrect received %v != %v data: %v",
			on,
			len(data),
			string(outData),
		)
	}

	// Verify that the packet retains the sending peer address.
	outAddr := oa.String()
	expectedAddr := a1.String()
	if outAddr != expectedAddr {
		t.Fatalf(
			"expected remote addr %s but got %s",
			expectedAddr,
			outAddr,
		)
	}
}

// tempReadErr is a temporary net.Error like the dtls deadline error pion sctp
// leaves on a closed data channel.
type tempReadErr struct{}

func (tempReadErr) Error() string   { return "deadline exceeded" }
func (tempReadErr) Timeout() bool   { return true }
func (tempReadErr) Temporary() bool { return true }

// tempErrRwc fails every read with tempReadErr.
type tempErrRwc struct{ io.ReadWriteCloser }

func (tempErrRwc) Read([]byte) (int, error) { return 0, tempReadErr{} }

// TestRwcPacketConnReadErrNotTemporary checks that a read error is not a
// net.Error, so quic-go closes the transport instead of retrying forever.
func TestRwcPacketConnReadErrNotTemporary(t *testing.T) {
	// Read once from a conn whose reader fails with a temporary error.
	pc := NewRwcPacketConn(tempErrRwc{}, nil, nil)
	_, _, err := pc.ReadFrom(make([]byte, 16))

	// Require a wrapped error that is no longer a net.Error.
	if err == nil {
		t.Fatal("expected read error")
	}
	if _, ok := err.(net.Error); ok {
		t.Fatalf("read error %v is a net.Error", err)
	}
	if !errors.Is(err, tempReadErr{}) {
		t.Fatalf("read error %v does not wrap the cause", err)
	}
}

// deadlineRwc blocks each read until its read deadline passes, as a data
// channel blocks on a stream the remote peer never resets.
type deadlineRwc struct {
	io.ReadWriteCloser
	deadline chan time.Time
}

func (r deadlineRwc) Read([]byte) (int, error) {
	<-time.After(time.Until(<-r.deadline))
	return 0, os.ErrDeadlineExceeded
}

func (r deadlineRwc) SetReadDeadline(t time.Time) error {
	r.deadline <- t
	return nil
}

// TestRwcPacketConnReadDeadline checks that SetReadDeadline reaches the
// stream and wakes a blocked read, which quic-go's Transport.Close waits on.
func TestRwcPacketConnReadDeadline(t *testing.T) {
	// Block a read, then set a deadline of now as Transport.Close does.
	pc := NewRwcPacketConn(deadlineRwc{deadline: make(chan time.Time, 1)}, nil, nil)
	errCh := make(chan error, 1)
	go func() {
		_, _, err := pc.ReadFrom(make([]byte, 16))
		errCh <- err
	}()
	if err := pc.SetReadDeadline(time.Now()); err != nil {
		t.Fatal(err.Error())
	}

	// Require the read to return the deadline error, wrapped.
	select {
	case err := <-errCh:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("read error %v is not the deadline", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("read did not return after its deadline")
	}
}

// TestRwcPacketConnExpiredDeadlineCloses checks that an expired read deadline
// ends a read blocked on a stream without deadlines, as a browser data channel
// is, and that closing the conn afterwards does not close the stream again.
func TestRwcPacketConnExpiredDeadlineCloses(t *testing.T) {
	// Block a read on a pipe that offers only Read, Write and Close.
	local, remote := net.Pipe()
	defer remote.Close()
	var closes atomic.Int32
	pc := NewRwcPacketConn(struct {
		io.Reader
		io.Writer
		io.Closer
	}{local, local, closerFunc(func() error {
		closes.Add(1)
		return local.Close()
	})}, nil, nil)
	errCh := make(chan error, 1)
	go func() {
		_, _, err := pc.ReadFrom(make([]byte, 16))
		errCh <- err
	}()

	// Clearing the deadline leaves the stream open.
	if err := pc.SetReadDeadline(time.Time{}); err != nil || closes.Load() != 0 {
		t.Fatalf("cleared deadline: err=%v closes=%d", err, closes.Load())
	}

	// Expire the deadline as Transport.Close does.
	if err := pc.SetReadDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("read returned no error after its stream closed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("read did not return after its deadline")
	}

	// Close the conn again.
	if err := pc.Close(); err != nil || closes.Load() != 1 {
		t.Fatalf("second close: err=%v closes=%d", err, closes.Load())
	}
}

// closerFunc closes by calling itself.
type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// TestReadDeadline checks deadline changes around a pending read.
func TestReadDeadline(t *testing.T) {
	rd := deadline.New(t.Context())
	packets := make(chan *[]byte)
	result := make(chan error, 1)
	read := func() { _, _, err := readPacket(rd, packets); result <- err }

	// Setting an expired deadline must end a read that started without one.
	go read()
	rd.Set(time.Now().Add(-time.Second))
	if err := <-result; !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("pending read returned %v, want deadline exceeded", err)
	}
	if _, _, err := readPacket(rd, packets); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("future read returned %v, want deadline exceeded", err)
	}

	// Clearing a future deadline keeps the read waiting for its packet.
	rd.Set(time.Now().Add(time.Hour))
	go read()
	rd.Set(time.Time{})
	pkt1 := []byte{1}
	packets <- &pkt1
	if err := <-result; err != nil {
		t.Fatal(err)
	}

	// A future deadline expires through the timer without another setter.
	rd.Set(time.Now().Add(10 * time.Millisecond))
	go read()
	if err := <-result; !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("timed read returned %v, want deadline exceeded", err)
	}

	// Extending an expired deadline allows the next packet to arrive.
	rd.Set(time.Now().Add(-time.Second))
	rd.Set(time.Now().Add(time.Hour))
	go read()
	pkt2 := []byte{2}
	packets <- &pkt2
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

// TestConnDeadlineConcurrent checks both deadline setters against pending reads
// on the framed and buffered connection adapters.
func TestConnDeadlineConcurrent(t *testing.T) {
	// Exercise both connection implementations through their deadline methods.
	for _, packet := range []bool{true, false} {
		name := "Conn"
		if packet {
			name = "PacketConn"
		}
		t.Run(name, func(t *testing.T) {
			// Hold a read pending on an otherwise idle in-memory stream.
			stream, remote := net.Pipe()
			defer remote.Close()
			var conn interface {
				SetDeadline(time.Time) error
				SetReadDeadline(time.Time) error
				Close() error
			}
			result := make(chan error, 1)
			if packet {
				pc := NewPacketConn(t.Context(), stream, nil, nil, 1500, 1)
				conn = pc
				go func() { _, _, err := pc.ReadFrom(make([]byte, 1)); result <- err }()
			} else {
				c := NewConn(t.Context(), stream, nil, nil, 1)
				conn = c
				go func() { _, err := c.Read(make([]byte, 1)); result <- err }()
			}
			defer conn.Close()

			// Exercise both setters concurrently before timing out the read.
			done := make(chan struct{}, 2)
			for _, set := range []func(time.Time) error{conn.SetDeadline, conn.SetReadDeadline} {
				go func() {
					for range 1000 {
						_ = set(time.Time{})
					}
					done <- struct{}{}
				}()
			}
			<-done
			<-done
			if err := conn.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
				t.Fatal(err)
			}
			if err := <-result; !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("pending read returned %v, want deadline exceeded", err)
			}
		})
	}
}

// TestPacketConnDropsOversizedPoolBuf checks that buffers larger than
// maxPooledPacketBufCap are dropped instead of pinned in the arena.
func TestPacketConnDropsOversizedPoolBuf(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	a1, a2 := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2}
	pc1 := NewPacketConn(t.Context(), c1, a1, a2, maxPooledPacketBufCap*2, 4)
	pc2 := NewPacketConn(t.Context(), c2, a2, a1, maxPooledPacketBufCap*2, 4)
	defer pc1.Close()
	defer pc2.Close()

	// Send and read a packet larger than maxPooledPacketBufCap.
	big := make([]byte, maxPooledPacketBufCap+1024)
	recv := make([]byte, len(big))
	done := make(chan error, 1)
	go func() {
		_, _, err := pc2.ReadFrom(recv)
		done <- err
	}()
	if _, err := pc1.WriteTo(big, a2); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Neither pool should retain the oversized slice.
	for name, pc := range map[string]*PacketConn{"tx": pc1, "rx": pc2} {
		if v := pc.ar.Get(); v != nil {
			bufp := v.(*[]byte)
			if cap(*bufp) > maxPooledPacketBufCap {
				t.Fatalf("%s arena retained oversized buffer cap=%d > %d", name, cap(*bufp), maxPooledPacketBufCap)
			}
		}
	}
}

// BenchmarkPacketConnReadWrite measures steady-state framed packet read/write
// allocations through PacketConn.
func BenchmarkPacketConnReadWrite(b *testing.B) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	a1, a2 := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2}
	pc1 := NewPacketConn(b.Context(), c1, a1, a2, 4096, 16)
	pc2 := NewPacketConn(b.Context(), c2, a2, a1, 4096, 16)
	defer pc1.Close()
	defer pc2.Close()

	payload := make([]byte, 256)
	recv := make([]byte, 256)

	// Warm both arenas before timing.
	done := make(chan error, 1)
	go func() {
		for range 16 {
			if _, _, err := pc2.ReadFrom(recv); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for range 16 {
		if _, err := pc1.WriteTo(payload, a2); err != nil {
			b.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		b.Fatal(err)
	}

	// Run one reader goroutine paired with b.N writes.
	readDone := make(chan error, 1)
	b.ReportAllocs()
	b.ResetTimer()
	go func() {
		for range b.N {
			if _, _, err := pc2.ReadFrom(recv); err != nil {
				readDone <- err
				return
			}
		}
		readDone <- nil
	}()
	for range b.N {
		if _, err := pc1.WriteTo(payload, a2); err != nil {
			b.Fatal(err)
		}
	}
	if err := <-readDone; err != nil {
		b.Fatal(err)
	}
}
