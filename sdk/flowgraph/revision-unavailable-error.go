package s4wave_flowgraph

import "strconv"

// RevisionUnavailableError reports that an explicitly reviewed live revision
// or prepared revision is unavailable (for example, superseded by a newer live
// revision, missing, or withdrawn), preventing Resume from silently running a
// different revision.
type RevisionUnavailableError struct {
	// RequestedRevision is the reviewed live revision requested, or zero when a
	// prepared revision ID was requested.
	RequestedRevision uint64
	// PreparedRevisionID is the reviewed prepared revision ID requested, or
	// empty when a live revision number was requested.
	PreparedRevisionID string
	// ActiveRevision is the current live Flowgraph revision observed.
	ActiveRevision uint64
	// Reason describes why the requested revision is unavailable.
	Reason string
}

// Error describes the unavailable reviewed revision alongside the active one.
func (e *RevisionUnavailableError) Error() string {
	// Format a prepared revision error with its ID and the active live revision.
	if e.PreparedRevisionID != "" {
		msg := "prepared revision " + strconv.Quote(e.PreparedRevisionID) + " is unavailable"
		if e.Reason != "" {
			msg += ": " + e.Reason
		}
		if e.ActiveRevision != 0 {
			msg += " (active revision is " + strconv.FormatUint(e.ActiveRevision, 10) + ")"
		}
		return msg
	}

	// Format an exact live revision mismatch naming both reviewed and active revisions.
	msg := "reviewed flowgraph revision " + strconv.FormatUint(e.RequestedRevision, 10) + " is unavailable"
	if e.Reason != "" {
		msg += ": " + e.Reason
	}
	if e.ActiveRevision != 0 {
		msg += " (active revision is " + strconv.FormatUint(e.ActiveRevision, 10) + ")"
	}
	return msg
}

// _ is a type assertion.
var _ error = (*RevisionUnavailableError)(nil)
