package usernet

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// guestFlow is a guest's end of one TCP flow through a Stack, whose host socket
// is a pipe that the test holds the other end of.
type guestFlow struct {
	*testing.T
	// stack is the network under test.
	stack *Stack
	// frames receives what the Stack sends the guest.
	frames chan []byte
	// host is the far end of the host socket.
	host net.Conn
	// seq is the next guest sequence number.
	seq uint32
	// ack is the next expected host sequence number.
	ack uint32
}

// flowDest is the host that a guestFlow talks to.
var flowDest = netip.MustParseAddr("203.0.113.50")

// newGuestFlow opens a flow whose guest advertises window.
func newGuestFlow(t *testing.T, window uint16) *guestFlow {
	// Serve the flow from a pipe.
	t.Helper()
	near, far := net.Pipe()
	g := &guestFlow{T: t, frames: make(chan []byte, 4096), host: far, seq: 1000}
	cfg := testConfig()
	cfg.Dialer = dialerFunc(func(context.Context, string, string) (net.Conn, error) { return near, nil })
	g.stack = New(cfg, func(frame []byte) { g.frames <- bytes.Clone(frame) }, nil)
	t.Cleanup(func() {
		_ = g.stack.Close()
		_ = far.Close()
	})

	// Shake hands.
	g.send(tcpFlagSYN, window, nil)
	g.seq++
	g.ack = g.next().seq + 1
	g.send(tcpFlagACK, window, nil)
	return g
}

// send transmits one segment at the current sequence numbers.
func (g *guestFlow) send(flags byte, window uint16, data []byte) {
	cfg := testConfig()
	msg := buildTCP(cfg.GuestIP, flowDest, &tcpPacket{
		sport: 41000, dport: 80, seq: g.seq, ack: g.ack, flags: flags, winsize: window,
	}, data, 0)
	g.stack.HandleOutbound(buildEth(routerMAC, cfg.GuestMAC, ethTypeIPv4, buildIPv4(ipProtoTCP, cfg.GuestIP, flowDest, msg)))
}

// next returns the next segment for the guest.
func (g *guestFlow) next() *tcpPacket {
	g.Helper()
	synctest.Wait()
	select {
	case frame := <-g.frames:
		return parseTCPInbound(g.T, frame)
	default:
		g.Fatal("the stack sent no segment")
		return nil
	}
}

// TestDNSDoesNotHoldGuest resolves a name whose server never answers. The guest
// CPU must go on meanwhile.
func TestDNSDoesNotHoldGuest(t *testing.T) {
	// Hang every query until the Stack closes.
	cfg := testConfig()
	cfg.Resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	stack := New(cfg, func([]byte) {}, nil)
	defer func() { _ = stack.Close() }()

	// Transmit from the guest CPU.
	done := make(chan struct{})
	go func() {
		defer close(done)
		query := buildUDP(cfg.GuestIP, cfg.DNSServer, 53000, 53, buildDNSQuery(1, "example.test", 1))
		stack.HandleOutbound(buildEth(routerMAC, cfg.GuestMAC, ethTypeIPv4, buildIPv4(ipProtoUDP, cfg.GuestIP, cfg.DNSServer, query)))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the guest CPU waits for the name server")
	}
}

// TestDialDoesNotHoldGuest opens a connection to a host that never answers. The
// guest CPU must go on meanwhile, and a repeated SYN must not dial again.
func TestDialDoesNotHoldGuest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Hang every dial until the Stack closes.
		var dials atomic.Int32
		cfg := testConfig()
		cfg.Dialer = dialerFunc(func(ctx context.Context, _, _ string) (net.Conn, error) {
			dials.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		stack := New(cfg, func([]byte) {}, nil)

		// Transmit from the guest CPU.
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range 2 {
				stack.HandleOutbound(buildTCPFrame(cfg, flowDest, 41000, 80, 1000, 0, tcpFlagSYN, nil))
			}
		}()

		// Require it to return first.
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("the guest CPU waits for the host")
		}
		if got := dials.Load(); got != 1 {
			t.Errorf("dials = %d, want 1", got)
		}
		_ = stack.Close()
		<-done
	})
}

// TestTCPSlowHostKeepsGuestData sends more than the host reads. The guest CPU
// must not wait, the window must close, and the host must get every byte.
func TestTCPSlowHostKeepsGuestData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Send until the window closes.
		g := newGuestFlow(t, 64240)
		var sent []byte
		for i := range 100 {
			data := bytes.Repeat([]byte{byte(i)}, 1000)
			before := len(sent)
			stuck := make(chan struct{})
			go func() {
				defer close(stuck)
				g.send(tcpFlagACK, 64240, data)
			}()
			synctest.Wait()
			select {
			case <-stuck:
			default:
				_ = g.host.Close()
				<-stuck
				t.Fatal("the guest CPU waits for the host")
			}
			reply := g.next()
			sent = append(sent, data[:reply.ack-g.seq]...)
			g.seq = reply.ack
			if len(sent)-before < len(data) {
				break
			}
		}
		if len(sent) == 100*1000 {
			t.Fatal("the window never closed")
		}

		// Read it all, and expect the window to open again.
		got := make([]byte, len(sent))
		if _, err := io.ReadFull(g.host, got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, sent) {
			t.Fatal("the host got other bytes than the guest sent")
		}
		if g.next().winsize < 1460 {
			t.Fatal("the window stays closed")
		}
	})
}

// TestTCPWaitsForGuestWindow delivers host data to a guest without room. Nothing
// repeats a segment, so the Stack must hold it until the guest opens the window.
func TestTCPWaitsForGuestWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Offer data while the window is closed.
		g := newGuestFlow(t, 0)
		if _, err := g.host.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(g.frames) != 0 {
			t.Fatal("the stack sent data the guest has no room for")
		}

		// Open it a little, then fully.
		g.send(tcpFlagACK, 3, nil)
		if got := string(g.next().data); got != "hel" {
			t.Fatalf("segment = %q, want hel", got)
		}
		g.ack += 3
		g.send(tcpFlagACK, 64240, nil)
		if got := string(g.next().data); got != "lo" {
			t.Fatalf("segment = %q, want lo", got)
		}
	})
}

// TestTCPDataWithFIN ends the guest's side with a segment that also carries its
// last bytes, as Linux does.
func TestTCPDataWithFIN(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Collect what the host gets.
		g := newGuestFlow(t, 64240)
		got := make([]byte, 4)
		read := make(chan error, 1)
		go func() {
			_, err := io.ReadFull(g.host, got)
			read <- err
		}()

		// Send both at once.
		g.send(tcpFlagACK|tcpFlagFIN, 64240, []byte("last"))
		if reply := g.next(); reply.ack != g.seq+5 || reply.flags&tcpFlagRST != 0 {
			t.Errorf("ack = %d, flags = %#x, want %d", reply.ack, reply.flags, g.seq+5)
		}
		synctest.Wait()
		select {
		case err := <-read:
			if err != nil || string(got) != "last" {
				t.Errorf("the host got %q, %v", got, err)
			}
		default:
			t.Error("the host did not get the last bytes")
			_ = g.host.Close()
		}
	})
}

// TestTCPSlowGuestHoldsHost sends the guest far more than it takes. The Stack
// must stop reading from the host instead of keeping all of it.
func TestTCPSlowGuestHoldsHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Offer 8 MiB to a guest that acknowledges nothing.
		g := newGuestFlow(t, 64240)
		var taken atomic.Int64
		go func() {
			chunk := make([]byte, 1<<10)
			for range 8 << 10 {
				n, err := g.host.Write(chunk)
				taken.Add(int64(n))
				if err != nil {
					return
				}
			}
		}()

		// Measure what the Stack took.
		synctest.Wait()
		if got := taken.Load(); got > 1<<20 {
			t.Fatalf("the stack holds %d bytes for the guest", got)
		}
	})
}

// TestUDPFlowExpires checks that a UDP flow ends after a time without traffic
// and that traffic keeps it.
func TestUDPFlowExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Discard what the guest sends.
		cfg := testConfig()
		cfg.Dialer = dialerFunc(func(context.Context, string, string) (net.Conn, error) {
			near, far := net.Pipe()
			go func() {
				_, _ = io.Copy(io.Discard, far)
				_ = far.Close()
			}()
			return near, nil
		})
		stack := New(cfg, func([]byte) {}, nil)
		defer func() { _ = stack.Close() }()
		flows := func() int {
			stack.mtx.Lock()
			defer stack.mtx.Unlock()
			return len(stack.udp)
		}

		// Keep the flow busy for half an hour.
		for range 30 {
			msg := buildUDP(cfg.GuestIP, flowDest, 40000, 9, []byte("x"))
			stack.HandleOutbound(buildEth(routerMAC, cfg.GuestMAC, ethTypeIPv4, buildIPv4(ipProtoUDP, cfg.GuestIP, flowDest, msg)))
			time.Sleep(time.Minute)
			if flows() != 1 {
				t.Fatal("a busy flow ended")
			}
		}

		// Leave it alone.
		time.Sleep(time.Hour)
		synctest.Wait()
		if got := flows(); got != 0 {
			t.Fatalf("%d idle flows remain", got)
		}
	})
}
