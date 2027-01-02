package status

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus/inmem"
	cdc "github.com/aperturerobotics/controllerbus/directive/controller"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
	"github.com/sirupsen/logrus"
)

type errRecoveryStream struct {
	s4wave_status.SRPCSystemStatusService_WatchRecoveryStatusStream
	ctx context.Context
}

func (s *errRecoveryStream) Context() context.Context {
	return s.ctx
}

func (s *errRecoveryStream) Send(*s4wave_status.WatchRecoveryStatusResponse) error {
	return errors.New("send failed")
}

func TestWatchRecoveryStatusStopsWatchersOnSendError(t *testing.T) {
	b := inmem.NewBus(cdc.NewController(t.Context(), logrus.NewEntry(logrus.New())))
	res := NewStatusResource(b, nil)

	// Keep stream context alive after Send fails; WatchRecoveryStatus must stop
	// all 4 watcher goroutines rather than leaking them until streamCtx ends.
	streamCtx, cancelStream := context.WithCancel(t.Context())
	defer cancelStream()

	runtime.GC()
	before := runtime.NumGoroutine()

	for range 20 {
		err := res.WatchRecoveryStatus(&s4wave_status.WatchRecoveryStatusRequest{}, &errRecoveryStream{ctx: streamCtx})
		if err == nil {
			t.Fatal("expected send error")
		}
	}

	// Give any exiting goroutines a brief moment to settle.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= before+10 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	after := runtime.NumGoroutine()
	t.Fatalf("WatchRecoveryStatus leaked goroutines on Send error: before=%d after=%d", before, after)
}
