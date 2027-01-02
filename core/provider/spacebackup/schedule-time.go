package provider_spacebackup

import (
	"time"

	"github.com/pkg/errors"
)

// ParseScheduleTimeOfDay parses a strict 24-hour "HH:MM" wall-clock time of
// day (00:00 through 23:59) and returns its hour and minute.
func ParseScheduleTimeOfDay(raw string) (int, int, error) {
	// Require the exact five-character HH:MM layout with ASCII digits.
	if len(raw) != 5 || raw[2] != ':' {
		return 0, 0, errors.Errorf("invalid schedule time of day %q: want 24-hour HH:MM (00:00 to 23:59)", raw)
	}
	for _, idx := range []int{0, 1, 3, 4} {
		if raw[idx] < '0' || raw[idx] > '9' {
			return 0, 0, errors.Errorf("invalid schedule time of day %q: want 24-hour HH:MM (00:00 to 23:59)", raw)
		}
	}

	// Check the 24-hour clock bounds.
	hour := int(raw[0]-'0')*10 + int(raw[1]-'0')
	minute := int(raw[3]-'0')*10 + int(raw[4]-'0')
	if hour > 23 || minute > 59 {
		return 0, 0, errors.Errorf("invalid schedule time of day %q: want 24-hour HH:MM (00:00 to 23:59)", raw)
	}
	return hour, minute, nil
}

// NextTimeOfDay returns the earliest wall-clock occurrence of hour:minute in
// after's location that is strictly after after.
func NextTimeOfDay(after time.Time, hour, minute int) time.Time {
	// Try today's wall-clock occurrence first, advancing a calendar day when it
	// is not after the reference time so DST transitions preserve wall-clock time.
	y, m, d := after.Date()
	loc := after.Location()
	cand := time.Date(y, m, d, hour, minute, 0, 0, loc)
	if !cand.After(after) {
		cand = time.Date(y, m, d+1, hour, minute, 0, 0, loc)
	}
	return cand
}

// nextTimeOfDayAtOrAfter returns the earliest wall-clock occurrence of
// hour:minute in at's location that is at or after at.
func nextTimeOfDayAtOrAfter(at time.Time, hour, minute int) time.Time {
	// Try today's wall-clock occurrence first, advancing a calendar day when it
	// precedes at so DST transitions preserve wall-clock time.
	y, m, d := at.Date()
	loc := at.Location()
	cand := time.Date(y, m, d, hour, minute, 0, 0, loc)
	if cand.Before(at) {
		cand = time.Date(y, m, d+1, hour, minute, 0, 0, loc)
	}
	return cand
}
