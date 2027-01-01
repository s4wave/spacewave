// Package track sends a live stream of coded units as independently decodable
// groups. It reads only a frame's keyframe flag and a group's identity; the codec
// that composes it defines the group format and the units.
// Each control or group packet begins with the protobuf payload's byte count
// as a little-endian uint32.
package track

import (
	"cmp"
	"context"
	"io"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
)

// Sender delivers one subscription with a separate stream for each group.
type Sender struct {
	// ctx ends the subscription and all of its group writers.
	ctx context.Context
	// cancel ends the subscription independently of its parent.
	cancel context.CancelFunc
	// subscriptionID is the ID to send. Empty takes the ID from the source header.
	subscriptionID string
	// window bounds each group's unwritten frames, including the active write.
	window int
	// write opens a group and runs its frame writer.
	write WriteGroup
	// requestKeyframe signals an encoder after a drop. It can be nil.
	requestKeyframe func()
	// replaceKeyframe lets a new keyframe cancel the write of an older one. It
	// suits a writer that hands over whole frames and wastes nothing it sent.
	replaceKeyframe bool

	// bcast guards the groups, next sequence and pending request.
	bcast broadcast.Broadcast
	// group is the newest group. It takes the deltas, and it waits for its turn
	// while finishing is set.
	group *sendGroup
	// finishing is the older group that still writes its keyframe, or nil.
	finishing *sendGroup
	// sequence is the last assigned group number, including failed opens.
	sequence uint64
	// dropped records whether the newest group lost a frame, to a full window or
	// to a failed write. Only a newer keyframe can then bring the viewer further.
	dropped bool
	// keyRequested records whether the source has been asked for a keyframe.
	keyRequested bool
	// written counts the frames written whole.
	written uint64
}

// sendGroup holds a group's unwritten frames under the sender's broadcast lock.
type sendGroup struct {
	// header describes the group. Its sequence is set when the group starts.
	header *GroupHeader
	// cancel interrupts the writer once the group has started.
	cancel context.CancelFunc
	// frames is the ring of unwritten frames.
	frames []*Frame
	// head is the index of the oldest unwritten frame.
	head int
	// count includes the frame currently being written.
	count int
	// sealed prevents further deltas from joining this group.
	sealed bool
	// opened records that the keyframe was written whole.
	opened bool
}

// NewSender creates a sender for one subscription.
// Pass an empty subscriptionID to relay the ID from each source header.
// requestKeyframe must be safe for concurrent calls and return without waiting
// for the encoder. Pass nil for a source that supplies its own keyframes.
func NewSender(
	ctx context.Context,
	subscriptionID string,
	window int,
	write WriteGroup,
	requestKeyframe func(),
) (*Sender, error) {
	// Require the information needed to begin a group.
	if window < 1 || write == nil {
		return nil, errors.New("frame sender requires a positive window and group writer")
	}

	// Derive a lifetime for the subscription and its groups.
	ctx, cancel := context.WithCancel(ctx)
	return &Sender{
		ctx:             ctx,
		cancel:          cancel,
		subscriptionID:  subscriptionID,
		window:          window,
		write:           write,
		requestKeyframe: requestKeyframe,
	}, nil
}

// Send queues a frame in capture order without waiting for stream I/O.
// A keyframe supplies the group format in header. The sender assigns the
// subscription ID and sequence. Deltas can pass a nil header.
// The caller keeps the frame and the format immutable after Send.
// Call Send with frames from one source in capture order.
// A true result means the sender queued the frame for writing.
func (s *Sender) Send(header *GroupHeader, frame *Frame) bool {
	// Decide where the frame belongs and seal the group on the first gap.
	var previous *sendGroup
	var queued, request bool
	locked := s.bcast.Lock()
	switch {
	case s.ctx.Err() != nil:
	case frame.GetKeyframe():
		// Bind the next group to its subscription.
		subscriptionID := cmp.Or(s.subscriptionID, header.GetSubscriptionId())
		if subscriptionID == "" {
			break
		}

		// Queue the keyframe at the head of a new group, which takes the deltas.
		previous = s.group
		s.group = &sendGroup{
			header: &GroupHeader{
				SubscriptionId: subscriptionID,
				Format:         header.GetFormat(),
				KeyEpoch:       header.GetKeyEpoch(),
				SenderSalt:     header.GetSenderSalt(),
			},
			frames: make([]*Frame, s.window),
			count:  1,
			sealed: s.window == 1,
		}
		s.group.frames[0] = frame
		s.dropped, s.keyRequested = false, false
		queued = true

		// Start the group, unless an older keyframe is still on its way. A slow
		// link would otherwise lose each keyframe to the next and never show one.
		if previous == nil || previous.opened || s.replaceKeyframe {
			s.startGroup()
			break
		}
		if s.finishing == nil {
			s.finishing = previous
			clear(previous.frames[1:])
			previous.count = 1
		}
		previous = nil
	case s.group != nil && !s.group.sealed && s.group.count < s.window:
		// Append the delta behind all earlier unwritten frames.
		g := s.group
		g.frames[(g.head+g.count)%s.window] = frame
		g.count++
		queued = true
		locked.Broadcast()
	default:
		// Keep the queued prefix and end intake until the next keyframe.
		request = s.sealGroup()
		locked.Broadcast()
	}
	locked.Unlock()

	// Close the stream of the group that was replaced and drop its unsent tail.
	if previous != nil {
		previous.cancel()
	}

	// Signal the encoder outside the sender lock.
	if request {
		s.requestKeyframe()
	}
	return queued
}

// writtenFrames returns the number of frames written whole so far.
func (s *Sender) writtenFrames() uint64 {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	return s.written
}

// Close cancels the subscription and interrupts its group writers.
func (s *Sender) Close() error {
	s.cancel()
	return nil
}

// startGroup starts the newest group's writer under s.bcast.
func (s *Sender) startGroup() {
	// Number the group in the order that the viewer receives them.
	s.sequence++
	s.group.header.GroupSequence = s.sequence

	// Write until the group ends or a newer one resets it.
	ctx, cancel := context.WithCancel(s.ctx)
	s.group.cancel = cancel
	go s.runGroup(ctx, s.group)
}

// runGroup writes one group, then starts the group that waited for it. It
// requests a keyframe if the newest group lost a frame by then.
func (s *Sender) runGroup(ctx context.Context, group *sendGroup) {
	// The writer returns on an ended group or an I/O error.
	defer group.cancel()
	if ctx.Err() == nil {
		_ = s.write(ctx, group.header, func(write func(*Frame) error) error {
			return s.drainGroup(ctx, group, write)
		})
	}

	// Hand over to the waiting group, or close intake until the next keyframe.
	var request bool
	locked := s.bcast.Lock()
	switch group {
	case s.finishing:
		s.finishing = nil
		s.startGroup()
		request = s.needKeyframe()
	case s.group:
		s.dropped = s.dropped || !group.sealed
		s.group = nil
		request = s.needKeyframe()
	}
	locked.Unlock()

	// Signal the encoder outside the sender lock.
	if request {
		s.requestKeyframe()
	}
}

// drainGroup writes the queued prefix and stops when the sender retires it.
func (s *Sender) drainGroup(ctx context.Context, group *sendGroup, write func(*Frame) error) error {
	for {
		// Peek at the queue without freeing the slot of a blocked write.
		var frame *Frame
		var wait <-chan struct{}
		locked := s.bcast.Lock()
		switch {
		case ctx.Err() != nil || (s.group != group && group.opened):
		case group.count != 0:
			frame = group.frames[group.head]
		case !group.sealed:
			wait = locked.WaitCh()
		}
		locked.Unlock()

		// A sealed group finishes once its prefix is written.
		if frame == nil {
			if wait == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return nil
			case <-wait:
				continue
			}
		}

		// Retire the frame only after its write succeeds.
		if err := write(frame); err != nil {
			return err
		}
		retire := s.bcast.Lock()
		group.frames[group.head] = nil
		group.head = (group.head + 1) % s.window
		group.count--
		group.opened = true
		s.written++
		retire.Unlock()
	}
}

// sealGroup stops intake under s.bcast and reports whether to request a keyframe.
func (s *Sender) sealGroup() bool {
	// Close the group to later deltas while its writer drains the prefix.
	if s.group != nil {
		s.group.sealed = true
	}
	s.dropped = true
	return s.needKeyframe()
}

// needKeyframe records a keyframe request under s.bcast and reports whether to
// send it. It asks once for each newest group, and not while that group waits
// for its turn. The answer could only replace the waiting group, and would do so
// again and again for a viewer that takes nothing.
func (s *Sender) needKeyframe() bool {
	if s.ctx.Err() != nil || !s.dropped || s.keyRequested || s.finishing != nil || s.requestKeyframe == nil {
		return false
	}
	s.keyRequested = true
	return true
}

// _ is a type assertion.
var _ io.Closer = (*Sender)(nil)
