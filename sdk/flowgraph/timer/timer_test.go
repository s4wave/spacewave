package flowgraph_timer_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	flowgraph_eventsource "github.com/s4wave/spacewave/sdk/flowgraph/eventsource"
	flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
)

// TestScheduleIntervalAndDailyDefault verifies daily defaults, profile fallback
// intervals, anchor alignment, offline catch-up coalescing, and validation.
func TestScheduleIntervalAndDailyDefault(t *testing.T) {
	// Default schedule uses 24h when parameters and fallback are unset.
	sched, err := flowgraph_timer.ParseSchedule(nil, 0)
	if err != nil {
		t.Fatalf("ParseSchedule(nil, 0): %v", err)
	}
	base := time.Date(2026, 12, 28, 12, 30, 0, 0, time.UTC)
	wantFloor := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	wantNext := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	if got := sched.FloorSlot(base); !got.Equal(wantFloor) {
		t.Fatalf("FloorSlot = %s, want %s", got, wantFloor)
	}
	if got := sched.NextSlotAfter(wantFloor); !got.Equal(wantNext) {
		t.Fatalf("NextSlotAfter = %s, want %s", got, wantNext)
	}

	// Fallback interval applies when params omit interval and cron.
	fallbackSched, err := flowgraph_timer.ParseSchedule(nil, 6*time.Hour)
	if err != nil {
		t.Fatalf("ParseSchedule fallback: %v", err)
	}
	if got := fallbackSched.NextSlotAfter(wantFloor); !got.Equal(wantFloor.Add(6 * time.Hour)) {
		t.Fatalf("fallback NextSlotAfter = %s, want +6h", got)
	}

	// LatestDue coalesces 3 elapsed days into the latest elapsed boundary.
	threeDaysLater := wantFloor.Add(3*24*time.Hour + 45*time.Minute)
	due, ok := sched.LatestDue(wantFloor, threeDaysLater)
	wantDue := wantFloor.Add(3 * 24 * time.Hour)
	if !ok || !due.Equal(wantDue) {
		t.Fatalf("LatestDue = (%s, %v), want (%s, true)", due, ok, wantDue)
	}
	if _, ok := sched.LatestDue(wantDue, threeDaysLater); ok {
		t.Fatal("LatestDue fired twice within the same slot")
	}

	// Invalid and conflicting parameters fail with ErrInvalidSchedule.
	for _, params := range []map[string]string{
		{flowgraph_timer.ParameterInterval: "0s"},
		{flowgraph_timer.ParameterInterval: "500us"},
		{flowgraph_timer.ParameterInterval: "-1h"},
		{flowgraph_timer.ParameterInterval: "not-a-duration"},
		{flowgraph_timer.ParameterInterval: "1h", flowgraph_timer.ParameterCron: "0 3 * * *"},
		{flowgraph_timer.ParameterCron: "0 3 * * *", flowgraph_timer.ParameterAnchorUnixMs: "1000"},
	} {
		if _, err := flowgraph_timer.ParseSchedule(params, 0); !errors.Is(err, flowgraph_timer.ErrInvalidSchedule) {
			t.Fatalf("ParseSchedule(%v) err = %v, want ErrInvalidSchedule", params, err)
		}
	}
}

// TestScheduleCronExpressions verifies 5-field UTC cron parsing, boundary
// stepping, leap day matching, and rejection of impossible dates.
func TestScheduleCronExpressions(t *testing.T) {
	// Daily at 03:00 UTC steps across midnight and month-end cleanly.
	daily, err := flowgraph_timer.NewCronSchedule("0 3 * * *")
	if err != nil {
		t.Fatalf("NewCronSchedule daily: %v", err)
	}
	t0 := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	wantNext := time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC)
	if got := daily.NextSlotAfter(t0); !got.Equal(wantNext) {
		t.Fatalf("daily NextSlotAfter = %s, want %s", got, wantNext)
	}
	if got := daily.FloorSlot(time.Date(2026, 12, 31, 18, 15, 0, 0, time.UTC)); !got.Equal(t0) {
		t.Fatalf("daily FloorSlot = %s, want %s", got, t0)
	}

	// Leap-day schedule finds Feb 29 2028 cleanly.
	leap, err := flowgraph_timer.NewCronSchedule("30 4 29 2 *")
	if err != nil {
		t.Fatalf("NewCronSchedule leap: %v", err)
	}
	wantLeap := time.Date(2028, 2, 29, 4, 30, 0, 0, time.UTC)
	if got := leap.NextSlotAfter(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); !got.Equal(wantLeap) {
		t.Fatalf("leap NextSlotAfter = %s, want %s", got, wantLeap)
	}

	// Sunday 7 and range 7-7 match Sunday only (not all seven days).
	for _, expr := range []string{"0 0 * * 7", "0 0 * * 7-7"} {
		sunSched, err := flowgraph_timer.NewCronSchedule(expr)
		if err != nil {
			t.Fatalf("NewCronSchedule(%q): %v", expr, err)
		}
		wantSun1 := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
		if got := sunSched.NextSlotAfter(time.Date(2026, 12, 26, 23, 0, 0, 0, time.UTC)); !got.Equal(wantSun1) {
			t.Fatalf("%s first NextSlotAfter = %s, want %s", expr, got, wantSun1)
		}
		wantSun2 := time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC)
		if got := sunSched.NextSlotAfter(wantSun1); !got.Equal(wantSun2) {
			t.Fatalf("%s second NextSlotAfter = %s, want %s (must skip Mon-Sat)", expr, got, wantSun2)
		}
	}

	// Ranges 5-7 and 5-07 match Friday, Saturday, and Sunday only.
	for _, expr := range []string{"0 0 * * 5-7", "0 0 * * 5-07"} {
		weekendSched, err := flowgraph_timer.NewCronSchedule(expr)
		if err != nil {
			t.Fatalf("NewCronSchedule(%q): %v", expr, err)
		}
		fri := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
		sat := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
		sun := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
		nextFri := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		if got := weekendSched.NextSlotAfter(time.Date(2026, 12, 24, 23, 0, 0, 0, time.UTC)); !got.Equal(fri) {
			t.Fatalf("%s fri = %s, want %s", expr, got, fri)
		}
		if got := weekendSched.NextSlotAfter(fri); !got.Equal(sat) {
			t.Fatalf("%s sat = %s, want %s", expr, got, sat)
		}
		if got := weekendSched.NextSlotAfter(sat); !got.Equal(sun) {
			t.Fatalf("%s sun = %s, want %s", expr, got, sun)
		}
		if got := weekendSched.NextSlotAfter(sun); !got.Equal(nextFri) {
			t.Fatalf("%s nextFri = %s, want %s", expr, got, nextFri)
		}
	}

	// Impossible calendar dates, inverted DOW ranges (7-5), and malformed expressions fail eagerly.
	for _, bad := range []string{
		"",
		"* * * *",
		"60 0 * * *",
		"0 24 * * *",
		"0 0 31 2 *",
		"*/0 * * * *",
		"0 0 * * 7-5",
		"0 0 * * 8",
	} {
		if _, err := flowgraph_timer.NewCronSchedule(bad); !errors.Is(err, flowgraph_timer.ErrInvalidSchedule) {
			t.Fatalf("NewCronSchedule(%q) err = %v, want ErrInvalidSchedule", bad, err)
		}
	}
}

// TestCursorCodec verifies cursor encoding, decoding, and malformed rejection.
func TestCursorCodec(t *testing.T) {
	// Empty cursor reports unset without error.
	if _, ok, err := flowgraph_timer.DecodeCursor(nil); err != nil || ok {
		t.Fatalf("DecodeCursor(nil) = (%v, %v), want (false, nil)", ok, err)
	}

	// Canonical timestamp round-trips with millisecond precision.
	slot := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	raw := flowgraph_timer.EncodeCursor(slot)
	got, ok, err := flowgraph_timer.DecodeCursor(raw)
	if err != nil || !ok || !got.Equal(slot) {
		t.Fatalf("DecodeCursor(%q) = (%s, %v, %v), want (%s, true, nil)", raw, got, ok, err, slot)
	}

	// Malformed cursors return ErrInvalidCursor.
	for _, bad := range [][]byte{[]byte("abc"), []byte(" 123"), []byte("123\n")} {
		if _, _, err := flowgraph_timer.DecodeCursor(bad); !errors.Is(err, flowgraph_timer.ErrInvalidCursor) {
			t.Fatalf("DecodeCursor(%q) err = %v, want ErrInvalidCursor", bad, err)
		}
	}
}

// TestTimerSourceWatchEventsAndRestartDeduplication exercises the real SRPC
// EventSourceService stream across initial baseline seeding, scheduled ticks,
// same-cursor restart with zero duplicates, and offline catch-up coalescing.
func TestTimerSourceWatchEventsAndRestartDeduplication(t *testing.T) {
	// Serve flowgraph_timer.Source over an in-process SRPC server pipe.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	start := time.Date(2026, 12, 28, 0, 30, 0, 0, time.UTC)
	clock := newFakeClock(start)
	src := flowgraph_timer.NewSource(clock, "backup/machine-profile", nil)
	mux := srpc.NewMux()
	if err := flowgraph_eventsource.SRPCRegisterEventSourceService(mux, src); err != nil {
		t.Fatal(err)
	}
	client := flowgraph_eventsource.NewSRPCEventSourceServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))),
	)
	params := map[string]string{flowgraph_timer.ParameterInterval: "1h"}

	// First stream with empty cursor establishes the 00:00Z baseline with zero events.
	s1Ctx, s1Cancel := context.WithCancel(ctx)
	strm1, err := client.WatchEvents(s1Ctx, &flowgraph_eventsource.WatchEventsRequest{Parameters: params})
	if err != nil {
		t.Fatal(err)
	}
	seedBatch, err := strm1.Recv()
	if err != nil {
		t.Fatalf("seed Recv: %v", err)
	}
	if len(seedBatch.GetEvents()) != 0 {
		t.Fatalf("seed batch had %d events, want 0", len(seedBatch.GetEvents()))
	}
	wantSeed := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	if got, ok, err := flowgraph_timer.DecodeCursor(seedBatch.GetNextCursor()); err != nil || !ok || !got.Equal(wantSeed) {
		t.Fatalf("seed cursor = (%s, %v, %v), want %s", got, ok, err, wantSeed)
	}

	// Advance clock to 01:00Z and verify exactly one tick event arrives.
	if err := clock.WaitActiveTimers(ctx, 1); err != nil {
		t.Fatal(err)
	}
	clock.Advance(30 * time.Minute)
	tick1Batch, err := strm1.Recv()
	if err != nil {
		t.Fatalf("tick1 Recv: %v", err)
	}
	wantTick1 := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	if len(tick1Batch.GetEvents()) != 1 || tick1Batch.GetEvents()[0].GetEventId() != flowgraph_timer.TickEventID(wantTick1) {
		t.Fatalf("tick1 events = %+v, want %s", tick1Batch.GetEvents(), flowgraph_timer.TickEventID(wantTick1))
	}
	if tick1Batch.GetEvents()[0].GetKey() != "backup/machine-profile" {
		t.Fatalf("tick1 key = %q, want backup/machine-profile", tick1Batch.GetEvents()[0].GetKey())
	}
	cursor1 := tick1Batch.GetNextCursor()
	s1Cancel()
	_ = strm1.Close()

	// Simulate restart with cursor1 while still inside the 01:00Z window: zero duplicates.
	clock.Advance(10 * time.Minute)
	s2Ctx, s2Cancel := context.WithCancel(ctx)
	strm2, err := client.WatchEvents(s2Ctx, &flowgraph_eventsource.WatchEventsRequest{
		Cursor:     cursor1,
		Parameters: params,
	})
	if err != nil {
		t.Fatal(err)
	}
	recvCh := make(chan *flowgraph_eventsource.WatchEventsResponse, 4)
	errCh := make(chan error, 1)
	go func() {
		for {
			resp, recvErr := strm2.Recv()
			if recvErr != nil {
				errCh <- recvErr
				return
			}
			recvCh <- resp
		}
	}()
	if err := clock.WaitActiveTimers(ctx, 1); err != nil {
		t.Fatal(err)
	}
	select {
	case dup := <-recvCh:
		t.Fatalf("unexpected duplicate batch after restart: %+v", dup)
	default:
	}

	// Close stream, simulate 3 hours offline, and reconnect: exactly one coalesced catch-up tick.
	s2Cancel()
	_ = strm2.Close()
	<-errCh
	clock.Advance(3 * time.Hour)
	s3Ctx, s3Cancel := context.WithCancel(ctx)
	defer s3Cancel()
	strm3, err := client.WatchEvents(s3Ctx, &flowgraph_eventsource.WatchEventsRequest{
		Cursor:     cursor1,
		Parameters: params,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer strm3.Close()
	catchUp, err := strm3.Recv()
	if err != nil {
		t.Fatalf("catch-up Recv: %v", err)
	}
	wantCatchUp := time.Date(2026, 12, 28, 4, 0, 0, 0, time.UTC)
	if len(catchUp.GetEvents()) != 1 || catchUp.GetEvents()[0].GetEventId() != flowgraph_timer.TickEventID(wantCatchUp) {
		t.Fatalf("catch-up events = %+v, want single tick %s", catchUp.GetEvents(), flowgraph_timer.TickEventID(wantCatchUp))
	}
	if got, ok, err := flowgraph_timer.DecodeCursor(catchUp.GetNextCursor()); err != nil || !ok || !got.Equal(wantCatchUp) {
		t.Fatalf("catch-up cursor = (%s, %v, %v), want %s", got, ok, err, wantCatchUp)
	}
}

// TestIntervalScheduleZeroAnchor verifies that omitting the optional anchor
// (zero time.Time{}) aligns to Unix epoch instead of overflowing time.Duration.
func TestIntervalScheduleZeroAnchor(t *testing.T) {
	// Construct an hourly schedule with the zero optional anchor.
	sched, err := flowgraph_timer.NewIntervalSchedule(time.Hour, time.Time{})
	if err != nil {
		t.Fatalf("NewIntervalSchedule(1h, zero): %v", err)
	}

	// Verify FloorSlot, NextSlotAfter, and LatestDue on a modern UTC timestamp.
	now := time.Date(2026, 12, 31, 15, 30, 0, 0, time.UTC)
	wantFloor := time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)
	if got := sched.FloorSlot(now); !got.Equal(wantFloor) {
		t.Fatalf("FloorSlot(%s) = %s, want %s", now, got, wantFloor)
	}
	wantNext := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	if got := sched.NextSlotAfter(now); !got.Equal(wantNext) {
		t.Fatalf("NextSlotAfter(%s) = %s, want %s", now, got, wantNext)
	}
	if due, ok := sched.LatestDue(wantFloor, now); ok {
		t.Fatalf("LatestDue(%s, %s) = (%s, true), want false", wantFloor, now, due)
	}
}

// TestIntervalScheduleRejectsSubMillisecondRemainder verifies that intervals
// with sub-millisecond remainders are rejected so millisecond cursor encoding
// can never truncate a slot and re-emit it after restart.
func TestIntervalScheduleRejectsSubMillisecondRemainder(t *testing.T) {
	// Reject direct construction with a fractional millisecond duration.
	if _, err := flowgraph_timer.NewIntervalSchedule(1500*time.Microsecond, time.Unix(0, 0).UTC()); !errors.Is(err, flowgraph_timer.ErrInvalidSchedule) {
		t.Fatalf("NewIntervalSchedule(1500us) err = %v, want ErrInvalidSchedule", err)
	}

	// Reject the same fractional duration through ParseSchedule parameters.
	if _, err := flowgraph_timer.ParseSchedule(map[string]string{flowgraph_timer.ParameterInterval: "1500us"}, 0); !errors.Is(err, flowgraph_timer.ErrInvalidSchedule) {
		t.Fatalf("ParseSchedule(1500us) err = %v, want ErrInvalidSchedule", err)
	}
}
