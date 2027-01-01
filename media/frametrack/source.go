package frametrack

import (
	"context"

	"github.com/s4wave/spacewave/media/track"
)

// Source produces one picture rendition in capture order for all viewers of a
// track.
type Source interface {
	// CanRequestKeyframe reports whether the source can encode a new keyframe
	// on demand.
	CanRequestKeyframe() bool
	// ReadFrame returns the next picture or io.EOF when the source ends.
	// Each keyframe includes its codec, size and decoder description in format.
	// The format can be nil for a delta. A source with a fixed format returns
	// the same message each time. The source leaves the returned messages and
	// their bytes immutable. Cancellation interrupts a pending read.
	ReadFrame(ctx context.Context) (format *PictureFormat, frame *track.Frame, err error)
	// RequestKeyframe asks the source for a keyframe as soon as it can make one.
	// Deltas go on until it arrives, for the viewers that can still decode them.
	// Calls return without waiting for the encoder and can race with reads
	// and shutdown. Multiple requests may share the same keyframe.
	RequestKeyframe()
	// Close stops the source and releases its encoder or device.
	Close() error
}

// TrackSource carries a picture source on a track. It encodes each keyframe's
// format as the group's format, once for each format message the source
// returns.
func TrackSource(source Source) track.Source {
	return &trackSource{Source: source}
}

// trackSource encodes a picture source's formats for its one reader.
type trackSource struct {
	// Source supplies the pictures, keyframe requests and Close.
	Source
	// format is the last format encoded into header.
	format *PictureFormat
	// header carries format's encoding and stays immutable.
	header *track.GroupHeader
}

// ReadFrame returns the next frame with its encoded format on a keyframe.
func (s *trackSource) ReadFrame(ctx context.Context) (*track.GroupHeader, *track.Frame, error) {
	format, frame, err := s.Source.ReadFrame(ctx)
	if err != nil || format == nil {
		return nil, frame, err
	}

	// Encode a format only when the source changes it.
	if format != s.format {
		data, err := format.MarshalVT()
		if err != nil {
			return nil, nil, err
		}
		s.format, s.header = format, &track.GroupHeader{Format: data}
	}
	return s.header, frame, nil
}

// _ is a type assertion.
var _ track.Source = (*trackSource)(nil)
