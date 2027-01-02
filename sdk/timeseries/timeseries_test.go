//go:build !goscript

package s4wave_timeseries_test

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/s4wave/spacewave/core/timeseries"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_timeseries "github.com/s4wave/spacewave/sdk/timeseries"
)

// TestRetentionStaysPositive checks that a retention longer than a Duration
// holds keeps samples for the longest Duration rather than a wrapped one.
func TestRetentionStaysPositive(t *testing.T) {
	const longest = uint64(math.MaxInt64 / time.Millisecond)
	for _, ms := range []uint64{1, longest, longest + 1, math.MaxUint64} {
		got := (&s4wave_timeseries.TimeSeriesMeta{RetentionMs: ms}).Retention()
		if want := min(ms, longest); got <= 0 || uint64(got/time.Millisecond) != want {
			t.Errorf("retention of %d ms is %v, want %d ms", ms, got, want)
		}
	}
}

// segmentStream is a WatchSegments stream that hands each response to a test.
type segmentStream struct {
	srpc.Stream
	ctx  context.Context
	sent chan *s4wave_timeseries.WatchSegmentsResponse
}

// Context returns the stream's context.
func (s *segmentStream) Context() context.Context { return s.ctx }

// Send hands the response to the test.
func (s *segmentStream) Send(resp *s4wave_timeseries.WatchSegmentsResponse) error {
	select {
	case s.sent <- resp:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// SendAndClose hands the last response to the test.
func (s *segmentStream) SendAndClose(resp *s4wave_timeseries.WatchSegmentsResponse) error {
	return s.Send(resp)
}

// TestWatchSegmentsFromTheStart checks that a watch from the earliest time
// sends each segment once.
func TestWatchSegmentsFromTheStart(t *testing.T) {
	// Create an empty object and its writer.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	const key = "timeseries/a"
	if err := s4wave_timeseries.Create(ctx, tb.WorldState, key, &s4wave_timeseries.TimeSeriesMeta{}); err != nil {
		t.Fatal(err)
	}
	store := timeseries.NewStore(key, timeseries.Config{Retention: time.Hour, StatusKey: s4wave_timeseries.StatusKey()})
	commit := func(ts int64) {
		t.Helper()
		if err := store.Append(labels.FromStrings("__name__", "a"), ts, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := timeseries.CommitStores(ctx, tb.Engine, store); err != nil {
			t.Fatal(err)
		}
	}
	commit(1000)

	// Watch from the earliest time a request can name.
	strm := &segmentStream{ctx: ctx, sent: make(chan *s4wave_timeseries.WatchSegmentsResponse)}
	done := make(chan error, 1)
	ws := world.NewEngineWorldState(tb.Engine, false)
	go func() {
		done <- s4wave_timeseries.NewResource(ws, tb.Engine, key).WatchSegments(&s4wave_timeseries.WatchSegmentsRequest{MinTime: math.MinInt64}, strm)
	}()
	next := func() []int64 {
		t.Helper()
		select {
		case resp := <-strm.sent:
			var times []int64
			for _, seg := range resp.GetSegments() {
				times = append(times, seg.GetMinTime())
			}
			return times
		case err := <-done:
			t.Fatalf("watch ended: %v", err)
			return nil
		}
	}

	// The first step sends the stored segment, and the second only the new one.
	if got := next(); len(got) != 1 || got[0] != 1000 {
		t.Fatalf("first step sent segments at %v, want 1000", got)
	}
	commit(2000)
	if got := next(); len(got) != 1 || got[0] != 2000 {
		t.Fatalf("second step sent segments at %v, want 2000", got)
	}
}
