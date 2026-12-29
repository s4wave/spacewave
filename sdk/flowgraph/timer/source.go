package flowgraph_timer

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	flowgraph_eventsource "github.com/s4wave/spacewave/sdk/flowgraph/eventsource"
)

// FallbackIntervalFunc supplies a default schedule interval when the Flowgraph
// node parameters do not specify interval or cron.
type FallbackIntervalFunc func(ctx context.Context) (time.Duration, error)

// Source serves Flowgraph EventSourceService for scheduled timer ticks using
// deterministic slot cursors and single-tick offline catch-up coalescing.
type Source struct {
	// clock provides current time and timers; defaults to RealClock.
	clock Clock
	// eventKey is attached to emitted SourceEvent.Key for keyed Steps.
	eventKey string
	// fallbackInterval optionally reads a dynamic fallback interval (for example
	// from MachineProfile.schedule_interval_seconds).
	fallbackInterval FallbackIntervalFunc
}

// NewSource constructs a Flowgraph timer EventSourceService server.
func NewSource(clock Clock, eventKey string, fallbackInterval FallbackIntervalFunc) *Source {
	if clock == nil {
		clock = NewRealClock()
	}
	return &Source{
		clock:            clock,
		eventKey:         eventKey,
		fallbackInterval: fallbackInterval,
	}
}

// WatchEvents streams deterministic schedule tick events strictly after the
// requested cursor until the stream context ends.
func (s *Source) WatchEvents(
	req *flowgraph_eventsource.WatchEventsRequest,
	strm flowgraph_eventsource.SRPCEventSourceService_WatchEventsStream,
) error {
	// Resolve fallback interval, schedule definition, and fire_immediately flag.
	ctx := strm.Context()
	var fallback time.Duration
	if s.fallbackInterval != nil {
		var err error
		fallback, err = s.fallbackInterval(ctx)
		if err != nil {
			return err
		}
	}
	params := req.GetParameters()
	sched, err := ParseSchedule(params, fallback)
	if err != nil {
		return err
	}
	fireImmediately, err := parseBoolParam(params[ParameterFireImmediately])
	if err != nil {
		return errors.Wrapf(ErrInvalidSchedule, "fire_immediately: %v", err)
	}

	// Establish the baseline cursor on an empty cursor or resume from stored cursor.
	lastSlot, hasCursor, err := DecodeCursor(req.GetCursor())
	if err != nil {
		return err
	}
	if !hasCursor {
		baseline := sched.FloorSlot(s.clock.Now().UTC())
		batch := &flowgraph_eventsource.WatchEventsResponse{
			NextCursor: EncodeCursor(baseline),
		}
		if fireImmediately {
			batch.Events = []*flowgraph_eventsource.SourceEvent{{
				EventId: TickEventID(baseline),
				Key:     s.eventKey,
				Port:    EventPortName,
			}}
		}
		if err := strm.Send(batch); err != nil {
			return err
		}
		lastSlot = baseline
	}

	// Emit each due slot after lastSlot and sleep on the clock until the next slot.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := s.clock.Now().UTC()
		if due, ok := sched.LatestDue(lastSlot, now); ok {
			batch := &flowgraph_eventsource.WatchEventsResponse{
				Events: []*flowgraph_eventsource.SourceEvent{{
					EventId: TickEventID(due),
					Key:     s.eventKey,
					Port:    EventPortName,
				}},
				NextCursor: EncodeCursor(due),
			}
			if err := strm.Send(batch); err != nil {
				return err
			}
			lastSlot = due
			continue
		}

		// Wait until the next schedule boundary or context cancellation.
		waitDur := sched.NextSlotAfter(lastSlot).Sub(now)
		if waitDur <= 0 {
			continue
		}
		timer := s.clock.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C():
			timer.Stop()
		}
	}
}

// parseBoolParam parses an optional boolean Flowgraph node parameter.
func parseBoolParam(raw string) (bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false, nil
	}
	return strconv.ParseBool(trimmed)
}

// _ is a type assertion.
var _ flowgraph_eventsource.SRPCEventSourceServiceServer = (*Source)(nil)
