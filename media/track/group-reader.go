package track

import (
	"io"

	"github.com/pkg/errors"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// maxGroupMessageSize bounds the encoded header and each frame at 16 MiB.
const maxGroupMessageSize = 16 << 20

// GroupReader reads the header and complete frames on one group stream.
type GroupReader struct {
	// session decodes length-prefixed messages from the stream.
	session *stream_packet.Session
	// header describes the group and stays immutable after construction.
	header *GroupHeader
	// started records whether the group's first frame has been read.
	started bool
}

// NewGroupReader reads and validates the group header.
// The caller owns strm and checks the header's subscription against the peer
// before reading any frames.
func NewGroupReader(strm io.ReadWriteCloser) (*GroupReader, error) {
	// Decode the first packet as the group header.
	session := stream_packet.NewSession(strm, maxGroupMessageSize)
	header := new(GroupHeader)
	if err := session.RecvMsg(header); err != nil {
		return nil, err
	}

	// Require the identity the registry routes on. The codec checks the format.
	if header.GetSubscriptionId() == "" || header.GetGroupSequence() == 0 {
		return nil, errors.New("track group is missing its identity")
	}

	return &GroupReader{session: session, header: header}, nil
}

// Header returns the immutable group metadata.
func (r *GroupReader) Header() *GroupHeader {
	return r.header
}

// ReadFrame reads the next frame. The caller stops reading at the first error.
func (r *GroupReader) ReadFrame() (*Frame, error) {
	// Decode one complete frame.
	frame := new(Frame)
	if err := r.session.RecvMsg(frame); err != nil {
		return nil, err
	}

	// Accept a keyframe at the start and deltas after it. A codec whose units
	// are all keyframes, such as JPEG, sends one frame per group.
	if frame.GetKeyframe() == r.started {
		return nil, errors.New("frame violates the group's keyframe order")
	}
	r.started = true
	return frame, nil
}

// relayTo forwards complete frames until the relay needs a newer group. It
// returns to end the stream, which has the sender ask for a keyframe.
func (r *GroupReader) relayTo(relay *Relay) {
	start := relay.sender.writtenFrames()
	for {
		// Take the next frame as long as it joins the relay's queue.
		frame, err := r.ReadFrame()
		if err != nil {
			return
		}
		if relay.enqueue(r.header, frame) {
			continue
		}

		// Discard deltas while the consumer took no frame since this group opened.
		// It has no use for a keyframe yet, which costs every viewer of the track.
		if frame.GetKeyframe() || !relay.stalledAt(r.header, start) {
			return
		}
	}
}

// resolveSubscription finds the group's claimed subscription within its peer's set.
// The caller holds the registry lock.
func (r *GroupReader) resolveSubscription(set *peerSubscriptions) (viewerSubscription, bool) {
	return set.resolveSubscription(r.header.GetSubscriptionId())
}
