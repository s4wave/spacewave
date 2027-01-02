package singleton_muxed_conn

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
)

type stubMuxedConn struct {
	closed atomic.Bool
}

func (c *stubMuxedConn) Close() error                                         { c.closed.Store(true); return nil }
func (c *stubMuxedConn) IsClosed() bool                                       { return c.closed.Load() }
func (c *stubMuxedConn) OpenStream(context.Context) (srpc.MuxedStream, error) { return nil, io.EOF }
func (c *stubMuxedConn) AcceptStream() (srpc.MuxedStream, error)              { return nil, io.EOF }

func TestWaitConnWakesAllConcurrentWaiters(t *testing.T) {
	t.Parallel()

	// Launch two concurrent WaitConn callers before SetConnection is called.
	smc := NewSingletonMuxedConn(t.Context(), true)
	defer smc.Close()

	const waiters = 2
	results := make(chan srpc.MuxedConn, waiters)
	var wg sync.WaitGroup
	for range waiters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			conn, err := smc.WaitConn(ctx)
			if err != nil {
				results <- nil
				return
			}
			results <- conn
		}()
	}

	// Give waiters a moment to enter WaitConn, then publish one connection.
	time.Sleep(20 * time.Millisecond)
	want := &stubMuxedConn{}
	if err := smc.SetConnection(want); err != nil {
		t.Fatalf("SetConnection: %v", err)
	}

	wg.Wait()
	close(results)
	for got := range results {
		if got != want {
			t.Fatalf("WaitConn returned %v, want %v (second waiter missed wakeup)", got, want)
		}
	}
}

func TestSetConnectionNilWhenClosedDoesNotPanic(t *testing.T) {
	t.Parallel()

	// Calling SetConnection(nil) on a closed singleton must return the close error cleanly.
	smc := NewSingletonMuxedConn(t.Context(), true)
	_ = smc.Close()
	if err := smc.SetConnection(nil); err == nil {
		t.Fatal("expected error from SetConnection(nil) after Close")
	}
}
