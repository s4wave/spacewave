package core_timelinerunner

import (
	"context"

	"github.com/s4wave/spacewave/net/link"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	"github.com/sirupsen/logrus"
)

// clockStreamHandler serves track/clock RTT synchronization probes from the
// controller's standing RunService so probes observe the live advancing
// playhead and deadline transitions.
type clockStreamHandler struct {
	// le logs clock stream errors at debug level.
	le *logrus.Entry
	// service is the authoritative standing RunService.
	service *s4wave_timeline_runner.RunService
}

// HandleMountedStream serves clock sync probes on ms until the stream closes.
func (h *clockStreamHandler) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	go func() {
		strm := ms.GetStream()
		defer strm.Close()
		err := s4wave_timeline_runner.ServeClockSyncStreamWithSnapshot(
			ctx,
			strm,
			h.service.ClockSnapshot,
			nil,
		)
		if err != nil && ctx.Err() == nil {
			h.le.WithError(err).Debug("timeline clock sync stream ended")
		}
	}()
	return nil
}

// _ is a type assertion.
var _ link.MountedStreamHandler = (*clockStreamHandler)(nil)
