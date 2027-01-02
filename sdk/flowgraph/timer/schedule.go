package flowgraph_timer

import (
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
)

const (
	// DefaultInterval is the default daily cadence when no schedule parameter
	// or profile interval is specified.
	DefaultInterval = 24 * time.Hour
	// MinInterval is the minimum interval representable by millisecond cursors.
	MinInterval = time.Millisecond
	// EventPortName is the Flowgraph EventSource output port name.
	EventPortName = "event"
	// ActivationPortTypeID is the Flowgraph activation port contract type ID.
	ActivationPortTypeID = "activation"
	// ParameterInterval configures a Go duration string such as "24h" or "15m".
	ParameterInterval = "interval"
	// ParameterCron configures a 5-field UTC cron expression such as "0 3 * * *".
	ParameterCron = "cron"
	// ParameterFireImmediately emits the initial baseline slot when cursor is empty.
	ParameterFireImmediately = "fire_immediately"
	// ParameterAnchorUnixMs aligns interval boundaries to a UTC Unix millisecond epoch.
	ParameterAnchorUnixMs = "anchor_unix_ms"
)

// Schedule computes deterministic UTC firing slots for either a fixed positive
// interval or a 5-field UTC cron expression.
type Schedule struct {
	// interval is the fixed cadence when cron is nil.
	interval time.Duration
	// anchor is the epoch alignment for interval schedules.
	anchor time.Time
	// cron holds the parsed 5-field UTC cron expression when set.
	cron *cronExpr
}

// NewIntervalSchedule constructs an interval Schedule with optional UTC anchor.
// A zero anchor defaults to the Unix epoch (1970-01-01T00:00:00Z). Intervals
// must be whole milliseconds so millisecond cursor encoding never truncates a
// firing slot.
func NewIntervalSchedule(interval time.Duration, anchor time.Time) (*Schedule, error) {
	// Require a positive whole-millisecond interval so cursors stay exact.
	if interval < MinInterval {
		return nil, errors.Wrapf(ErrInvalidSchedule, "interval %s must be at least %s", interval, MinInterval)
	}
	if interval%time.Millisecond != 0 {
		return nil, errors.Wrapf(ErrInvalidSchedule, "interval %s must be a whole multiple of %s", interval, MinInterval)
	}

	// Default an omitted anchor to Unix epoch so FloorSlot never overflows time.Duration.
	if anchor.IsZero() {
		anchor = time.Unix(0, 0).UTC()
	}
	return &Schedule{
		interval: interval,
		anchor:   anchor.UTC().Truncate(time.Millisecond),
	}, nil
}

// NewCronSchedule constructs a 5-field UTC cron Schedule.
func NewCronSchedule(expr string) (*Schedule, error) {
	parsed, err := parseCron(expr)
	if err != nil {
		return nil, err
	}
	return &Schedule{cron: parsed}, nil
}

// ParseSchedule parses Flowgraph event-source node parameters into a Schedule,
// falling back to fallbackInterval when > 0 and otherwise DefaultInterval (24h).
func ParseSchedule(params map[string]string, fallbackInterval time.Duration) (*Schedule, error) {
	// Read and trim schedule parameters and reject conflicting interval + cron.
	intervalStr := strings.TrimSpace(params[ParameterInterval])
	cronStr := strings.TrimSpace(params[ParameterCron])
	anchorStr := strings.TrimSpace(params[ParameterAnchorUnixMs])
	if intervalStr != "" && cronStr != "" {
		return nil, errors.Wrap(ErrInvalidSchedule, "interval and cron parameters cannot both be set")
	}

	// Handle 5-field UTC cron schedules.
	if cronStr != "" {
		if anchorStr != "" {
			return nil, errors.Wrap(ErrInvalidSchedule, "anchor_unix_ms cannot be combined with cron")
		}
		return NewCronSchedule(cronStr)
	}

	// Parse optional UTC anchor timestamp for interval alignment.
	anchor := time.Unix(0, 0).UTC()
	if anchorStr != "" {
		anchorMs, err := strconv.ParseInt(anchorStr, 10, 64)
		if err != nil {
			return nil, errors.Wrapf(ErrInvalidSchedule, "anchor_unix_ms %q: %v", anchorStr, err)
		}
		anchor = time.UnixMilli(anchorMs).UTC()
	}

	// Parse explicit interval parameter or apply fallback/default daily interval.
	if intervalStr != "" {
		d, err := time.ParseDuration(intervalStr)
		if err != nil {
			return nil, errors.Wrapf(ErrInvalidSchedule, "interval %q: %v", intervalStr, err)
		}
		return NewIntervalSchedule(d, anchor)
	}
	if fallbackInterval > 0 {
		return NewIntervalSchedule(fallbackInterval, anchor)
	}
	return NewIntervalSchedule(DefaultInterval, anchor)
}

// FloorSlot returns the latest schedule boundary at or before t (UTC).
func (s *Schedule) FloorSlot(t time.Time) time.Time {
	// Delegate cron schedules to backward calendar search.
	utc := t.UTC()
	if s.cron != nil {
		if slot, ok := s.cron.floorSlot(utc); ok {
			return slot
		}
		return utc.Truncate(time.Minute)
	}

	// Compute Euclidean floor multiple of s.interval relative to s.anchor.
	delta := utc.Sub(s.anchor)
	quot := delta / s.interval
	if delta%s.interval < 0 {
		quot--
	}
	return s.anchor.Add(quot * s.interval)
}

// NextSlotAfter returns the earliest schedule boundary strictly after t (UTC).
func (s *Schedule) NextSlotAfter(t time.Time) time.Time {
	// Delegate cron schedules to forward calendar search.
	utc := t.UTC()
	if s.cron != nil {
		if slot, ok := s.cron.nextSlotAfter(utc); ok {
			return slot
		}
		return utc.Truncate(time.Minute).Add(time.Minute)
	}

	// Advance one interval past the floor boundary at or before t.
	return s.FloorSlot(utc).Add(s.interval)
}

// LatestDue reports whether at least one schedule boundary lies in (after, now].
// When multiple boundaries elapsed while offline, it returns the latest boundary
// <= now so restart catch-up coalesces missed ticks into one trigger.
func (s *Schedule) LatestDue(after, now time.Time) (time.Time, bool) {
	// Check whether the earliest due boundary after the cursor has arrived.
	utcNow := now.UTC()
	nextDue := s.NextSlotAfter(after)
	if utcNow.Before(nextDue) {
		return time.Time{}, false
	}

	// Coalesce any missed offline ticks to the most recent elapsed slot.
	latest := s.FloorSlot(utcNow)
	if latest.Before(nextDue) {
		latest = nextDue
	}
	return latest, true
}

// String returns a concise representation of the schedule.
func (s *Schedule) String() string {
	if s.cron != nil {
		return "cron:" + s.cron.String()
	}
	return "interval:" + s.interval.String()
}
