package flowgraph_timer

import (
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
)

// maxCronSearchYears bounds forward and backward search while covering leap years.
const maxCronSearchYears = 5

// cronExpr represents a parsed 5-field UTC cron expression
// (minute hour day-of-month month day-of-week).
type cronExpr struct {
	// raw is the original normalized expression string.
	raw string
	// minutes holds allowed minutes 0..59 as bit flags.
	minutes uint64
	// hours holds allowed hours 0..23 as bit flags.
	hours uint64
	// daysOfMonth holds allowed days 1..31 as bit flags.
	daysOfMonth uint64
	// months holds allowed months 1..12 as bit flags.
	months uint64
	// daysOfWeek holds allowed weekdays 0..6 (Sunday=0) as bit flags.
	daysOfWeek uint64
	// domWild reports whether the day-of-month field was an unrestricted wildcard.
	domWild bool
	// dowWild reports whether the day-of-week field was an unrestricted wildcard.
	dowWild bool
}

// parseCron parses a 5-field UTC cron expression and rejects unsatisfiable dates.
func parseCron(expr string) (*cronExpr, error) {
	// Split and require exactly five whitespace-separated fields.
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, errors.Wrapf(ErrInvalidSchedule, "cron %q must have 5 fields, got %d", expr, len(fields))
	}

	// Parse minute and hour bitmasks.
	minutes, _, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return nil, errors.Wrapf(ErrInvalidSchedule, "cron minute %q: %v", fields[0], err)
	}
	hours, _, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return nil, errors.Wrapf(ErrInvalidSchedule, "cron hour %q: %v", fields[1], err)
	}

	// Parse calendar day, month, and weekday bitmasks plus wildcard flags.
	dom, domWild, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return nil, errors.Wrapf(ErrInvalidSchedule, "cron day-of-month %q: %v", fields[2], err)
	}
	months, _, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return nil, errors.Wrapf(ErrInvalidSchedule, "cron month %q: %v", fields[3], err)
	}
	dow, dowWild, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return nil, errors.Wrapf(ErrInvalidSchedule, "cron day-of-week %q: %v", fields[4], err)
	}

	// Verify the expression matches at least one real calendar date (rejects e.g. Feb 31).
	parsed := &cronExpr{
		raw:         strings.Join(fields, " "),
		minutes:     minutes,
		hours:       hours,
		daysOfMonth: dom,
		months:      months,
		daysOfWeek:  dow,
		domWild:     domWild,
		dowWild:     dowWild,
	}
	if _, ok := parsed.nextSlotAfter(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)); !ok {
		return nil, errors.Wrapf(ErrInvalidSchedule, "cron %q matches no calendar date", expr)
	}
	return parsed, nil
}

// String returns the normalized 5-field cron string.
func (c *cronExpr) String() string {
	return c.raw
}

// matchesDay reports whether t satisfies POSIX day-of-month and day-of-week matching.
func (c *cronExpr) matchesDay(t time.Time) bool {
	// Evaluate both day masks against t.
	domMatch := c.daysOfMonth&(1<<uint(t.Day())) != 0
	dowMatch := c.daysOfWeek&(1<<uint(t.Weekday())) != 0

	// Apply standard cron wildcard and union rules.
	if c.domWild && c.dowWild {
		return true
	}
	if c.domWild {
		return dowMatch
	}
	if c.dowWild {
		return domMatch
	}
	return domMatch || dowMatch
}

// nextSlotAfter returns the earliest matching UTC minute strictly after t.
func (c *cronExpr) nextSlotAfter(t time.Time) (time.Time, bool) {
	// Start at the next whole UTC minute and jump past non-matching months, days, and hours.
	cand := t.UTC().Truncate(time.Minute).Add(time.Minute)
	limit := cand.AddDate(maxCronSearchYears, 0, 0)
	for !cand.After(limit) {
		if c.months&(1<<uint(cand.Month())) == 0 {
			cand = time.Date(cand.Year(), cand.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !c.matchesDay(cand) {
			cand = time.Date(cand.Year(), cand.Month(), cand.Day()+1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if c.hours&(1<<uint(cand.Hour())) == 0 {
			cand = time.Date(cand.Year(), cand.Month(), cand.Day(), cand.Hour()+1, 0, 0, 0, time.UTC)
			continue
		}
		if c.minutes&(1<<uint(cand.Minute())) == 0 {
			cand = cand.Add(time.Minute)
			continue
		}
		return cand, true
	}
	return time.Time{}, false
}

// floorSlot returns the latest matching UTC minute at or before t.
func (c *cronExpr) floorSlot(t time.Time) (time.Time, bool) {
	// Walk backward from the current UTC minute, skipping non-matching months, days, and hours.
	cand := t.UTC().Truncate(time.Minute)
	limit := cand.AddDate(-maxCronSearchYears, 0, 0)
	for !cand.Before(limit) {
		if c.months&(1<<uint(cand.Month())) == 0 {
			cand = time.Date(cand.Year(), cand.Month(), 1, 0, 0, 0, 0, time.UTC).Add(-time.Minute)
			continue
		}
		if !c.matchesDay(cand) {
			cand = time.Date(cand.Year(), cand.Month(), cand.Day(), 0, 0, 0, 0, time.UTC).Add(-time.Minute)
			continue
		}
		if c.hours&(1<<uint(cand.Hour())) == 0 {
			cand = time.Date(cand.Year(), cand.Month(), cand.Day(), cand.Hour(), 0, 0, 0, time.UTC).Add(-time.Minute)
			continue
		}
		if c.minutes&(1<<uint(cand.Minute())) == 0 {
			cand = cand.Add(-time.Minute)
			continue
		}
		return cand, true
	}
	return time.Time{}, false
}

// parseCronField parses one comma-separated cron field into a bitmask.
func parseCronField(field string, minVal, maxVal int, allowSevenAsZero bool) (uint64, bool, error) {
	// Track whether the entire field is an unrestricted wildcard.
	if field == "" {
		return 0, false, errors.New("empty field")
	}
	isWild := field == "*"

	// Parse each comma-separated term into bits in [minVal, maxVal].
	var mask uint64
	for part := range strings.SplitSeq(field, ",") {
		if part == "" {
			return 0, false, errors.New("empty list item")
		}
		partMask, err := parseCronPart(part, minVal, maxVal, allowSevenAsZero)
		if err != nil {
			return 0, false, err
		}
		mask |= partMask
	}
	if mask == 0 {
		return 0, false, errors.New("field matched no values")
	}
	return mask, isWild, nil
}

// parseCronPart parses one wildcard, value, range, or stepped term. When
// allowSevenAsZero is true, endpoints are parsed in [minVal, 7] without
// pre-normalizing 7 to 0 so range ordering (for example 7-7, 5-07, 7-5) is
// checked before mapping 7 onto Sunday bit 0.
func parseCronPart(part string, minVal, maxVal int, allowSevenAsZero bool) (uint64, error) {
	// Split optional step suffix "/N" and compute the token ceiling.
	base, stepStr, hasStep := strings.Cut(part, "/")
	step := 1
	if hasStep {
		parsedStep, err := strconv.Atoi(stepStr)
		if err != nil || parsedStep <= 0 {
			return 0, errors.Errorf("invalid step %q", stepStr)
		}
		step = parsedStep
	}
	tokenMax := maxVal
	if allowSevenAsZero {
		tokenMax = 7
	}

	// Resolve raw start and end bounds before Sunday alias normalization.
	var start, end int
	switch {
	case base == "*":
		start, end = minVal, maxVal
	case strings.Contains(base, "-"):
		loStr, hiStr, ok := strings.Cut(base, "-")
		if !ok || strings.Contains(hiStr, "-") {
			return 0, errors.Errorf("invalid range %q", base)
		}
		var err error
		start, err = parseCronNumber(loStr, minVal, tokenMax)
		if err != nil {
			return 0, err
		}
		end, err = parseCronNumber(hiStr, minVal, tokenMax)
		if err != nil {
			return 0, err
		}
		if start > end {
			return 0, errors.Errorf("inverted range %q", base)
		}
	default:
		var err error
		start, err = parseCronNumber(base, minVal, tokenMax)
		if err != nil {
			return 0, err
		}
		end = start
		if hasStep {
			end = max(maxVal, start)
		}
	}

	// Set every bit in [start, end] stepping by step, mapping 7 to Sunday bit 0.
	var mask uint64
	for v := start; v <= end; v += step {
		bit := v
		if allowSevenAsZero && bit == 7 {
			bit = 0
		}
		mask |= 1 << uint(bit)
	}
	return mask, nil
}

// parseCronNumber parses one integer cron token within [minVal, maxVal].
func parseCronNumber(raw string, minVal, maxVal int) (int, error) {
	// Parse the decimal token and enforce the inclusive range.
	val, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errors.Errorf("invalid number %q", raw)
	}
	if val < minVal || val > maxVal {
		return 0, errors.Errorf("value %d out of range [%d,%d]", val, minVal, maxVal)
	}
	return val, nil
}
