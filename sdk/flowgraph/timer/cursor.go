package flowgraph_timer

import (
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
)

// EncodeCursor encodes a schedule slot timestamp as canonical UTC Unix
// millisecond decimal ASCII bytes.
func EncodeCursor(slot time.Time) []byte {
	return []byte(strconv.FormatInt(slot.UTC().UnixMilli(), 10))
}

// DecodeCursor parses cursor bytes previously emitted by EncodeCursor. An empty
// cursor returns (zero, false, nil) so the caller can establish its initial baseline.
func DecodeCursor(raw []byte) (time.Time, bool, error) {
	// Treat empty bytes as an unset cursor.
	if len(raw) == 0 {
		return time.Time{}, false, nil
	}

	// Reject surrounding whitespace and non-decimal cursor payloads.
	text := string(raw)
	if strings.TrimSpace(text) != text {
		return time.Time{}, false, errors.Wrapf(ErrInvalidCursor, "unexpected whitespace in %q", text)
	}
	ms, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return time.Time{}, false, errors.Wrapf(ErrInvalidCursor, "parse %q: %v", text, err)
	}
	return time.UnixMilli(ms).UTC(), true, nil
}

// TickEventID formats the deterministic Flowgraph SourceEvent EventId for one
// schedule slot.
func TickEventID(slot time.Time) string {
	return "tick-" + strconv.FormatInt(slot.UTC().UnixMilli(), 10)
}
