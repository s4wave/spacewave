package track

import "context"

// Source produces one rendition in capture order for all viewers of a track.
type Source interface {
	// CanRequestKeyframe reports whether the source can encode a new keyframe
	// on demand.
	CanRequestKeyframe() bool
	// ReadFrame returns the next frame or io.EOF when the source ends.
	// Each keyframe includes the group's format in header.
	// The header can be nil for a delta. The track assigns group identity.
	// The source leaves the returned message and its bytes immutable.
	// Cancellation interrupts a pending read.
	ReadFrame(ctx context.Context) (header *GroupHeader, frame *Frame, err error)
	// RequestKeyframe asks the source to make its next frame a keyframe.
	// Calls return without waiting for the encoder and can race with reads
	// and shutdown. Multiple requests may share the same keyframe.
	RequestKeyframe()
	// Close stops the source and releases its encoder or device.
	Close() error
}

// DemandAwareSource is an optional interface a Source may implement to start
// or stop upstream work as the track's viewer count crosses zero.
type DemandAwareSource interface {
	// SetActive reports whether at least one viewer is subscribed to the track.
	SetActive(active bool)
}
