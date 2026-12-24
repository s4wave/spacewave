package plugin_host_web

import (
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// noopWriter accepts and drops every packet.
type noopWriter struct{}

// WritePacket drops pkt.
func (noopWriter) WritePacket(*srpc.Packet) error { return nil }

// Close does nothing.
func (noopWriter) Close() error { return nil }

// TestHostCallsCloseJoinsHandler checks that close cancels a call in progress,
// waits until its handler returned and refuses the next call.
func TestHostCallsCloseJoinsHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Hold a call whose handler takes a second to stop.
		var returned atomic.Bool
		calls := newHostCalls(srpc.InvokerFunc(func(_, _ string, strm srpc.Stream) (bool, error) {
			<-strm.Context().Done()
			time.Sleep(time.Second)
			returned.Store(true)
			return true, nil
		}))
		held := srpc.NewServerRPC(t.Context(), calls, noopWriter{})
		if err := held.HandlePacket(srpc.NewCallStartPacket("svc", "method", nil, false)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		// End the execution.
		calls.close()
		if !returned.Load() {
			t.Fatal("close returned while the handler still ran")
		}

		// A stream that arrives later must not reach the released host mux.
		if _, err := calls.InvokeMethod("svc", "method", nil); !errors.Is(err, plugin.ErrWorkerGone) {
			t.Fatalf("call after close = %v, want ErrWorkerGone", err)
		}
	})
}
