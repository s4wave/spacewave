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

	// bcast guards the current group, next sequence and pending request.
	bcast broadcast.Broadcast
	// group is the newest group, which may still be draining its prefix.
	group *sendGroup
	// sequence is the last assigned group number, including failed opens.
	sequence uint64
	// keyRequested records whether the source has been asked for a keyframe.
	keyRequested bool
	// pendingHeader and pendingFrame hold the newest superseded keyframe for
	// window == 1 (keyframe-only tracks such as MJPEG) while one frame writes.
	pendingHeader *GroupHeader
	pendingFrame  *Frame
}

// sendGroup holds a group's unwritten frames under the sender's broadcast lock.
type sendGroup struct {
	// cancel interrupts the writer when a newer keyframe replaces the group.
	cancel context.CancelFunc
	// frames is the ring of unwritten frames.
	frames []*Frame
	// head is the index of the oldest unwritten frame.
	head int
	// count includes the frame currently being written.
	count int
	// sealed prevents further deltas from joining this group.
	sealed bool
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
	var group *sendGroup
	var groupCtx context.Context
	var groupHeader GroupHeader
	var queued, request bool
	s.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		switch {
		case s.ctx.Err() != nil:
			return
		case frame.GetKeyframe():
			// Bind the next group to its subscription.
			subscriptionID := cmp.Or(s.subscriptionID, header.GetSubscriptionId())
			if subscriptionID == "" {
				return
			}

			// For single-frame keyframe-only tracks (window == 1, such as MJPEG),
			// keep the newest waiting frame while the active frame finishes writing
			// so fast sources do not cancel every in-flight frame mid-write.
			if s.window == 1 && s.group != nil {
				s.pendingHeader = header
				s.pendingFrame = frame
				queued = true
				return
			}

			// Publish a new group with the keyframe at the head of its queue.
			previous = s.group
			var cancel context.CancelFunc
			groupCtx, cancel = context.WithCancel(s.ctx)
			group = &sendGroup{cancel: cancel, frames: make([]*Frame, s.window), count: 1, sealed: s.window == 1}
			group.frames[0] = frame
			s.sequence++
			groupHeader = GroupHeader{
				SubscriptionId: subscriptionID,
				GroupSequence:  s.sequence,
				Format:         header.GetFormat(),
				KeyEpoch:       header.GetKeyEpoch(),
				SenderSalt:     header.GetSenderSalt(),
			}
			s.group = group
			s.keyRequested = false
			queued = true
		case s.group != nil && !s.group.sealed && s.group.count < s.window:
			// Append the delta behind all earlier unwritten frames.
			g := s.group
			g.frames[(g.head+g.count)%s.window] = frame
			g.count++
			queued = true
			wake()
		default:
			// Keep the queued prefix and end intake until the next keyframe.
			request = s.sealGroup()
			wake()
		}
	})

	// Let the new group's writer proceed independently of the preceding stream.
	if previous != nil {
		previous.cancel()
	}
	if group != nil {
		go s.runGroup(groupCtx, group, &groupHeader)
	}

	// Signal the encoder outside the sender lock.
	if request {
		s.requestKeyframe()
	}
	return queued
}

// Close cancels the subscription and interrupts its group writers.
func (s *Sender) Close() error {
	s.cancel()
	return nil
}

// runGroup writes one group and requests recovery if its writer fails.
func (s *Sender) runGroup(ctx context.Context, group *sendGroup, header *GroupHeader) {
	// Clear the current group on exit and start any newest pending keyframe
	// for single-frame tracks, or request recovery after a wire failure.
	defer group.cancel()
	defer func() {
		// Release s.group and promote any queued single-frame keyframe under the lock.
		var request bool
		var nextGroup *sendGroup
		var nextCtx context.Context
		var nextHeader GroupHeader
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if s.group == group {
				request = ctx.Err() == nil && !group.sealed && s.sealGroup()
				s.group = nil
				if s.window == 1 && s.ctx.Err() == nil && s.pendingFrame != nil {
					hdr, fr := s.pendingHeader, s.pendingFrame
					s.pendingHeader, s.pendingFrame = nil, nil
					subscriptionID := cmp.Or(s.subscriptionID, hdr.GetSubscriptionId())
					if subscriptionID != "" {
						var cancel context.CancelFunc
						nextCtx, cancel = context.WithCancel(s.ctx)
						nextGroup = &sendGroup{cancel: cancel, frames: []*Frame{fr}, count: 1, sealed: true}
						s.sequence++
						nextHeader = GroupHeader{
							SubscriptionId: subscriptionID,
							GroupSequence:  s.sequence,
							Format:         hdr.GetFormat(),
							KeyEpoch:       hdr.GetKeyEpoch(),
							SenderSalt:     hdr.GetSenderSalt(),
						}
						s.group = nextGroup
					}
				}
			}
		})
		if nextGroup != nil {
			go s.runGroup(nextCtx, nextGroup, &nextHeader)
		}
		if request {
			s.requestKeyframe()
		}
	}()

	// The writer returns on an ended group or an I/O error. The defer
	// above handles the transition when the writer stopped unexpectedly.
	if ctx.Err() == nil {
		_ = s.write(ctx, header, func(write func(*Frame) error) error {
			return s.drainGroup(ctx, group, write)
		})
	}
}

// drainGroup writes the queued prefix and stops when the sender retires it.
func (s *Sender) drainGroup(ctx context.Context, group *sendGroup, write func(*Frame) error) error {
	for {
		// Peek at the queue without freeing the slot of a blocked write.
		var frame *Frame
		var wait <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			switch {
			case s.group != group || ctx.Err() != nil:
			case group.count != 0:
				frame = group.frames[group.head]
			case !group.sealed:
				wait = getWaitCh()
			}
		})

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
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			group.frames[group.head] = nil
			group.head = (group.head + 1) % s.window
			group.count--
		})
	}
}

// sealGroup stops intake and records a new keyframe request under s.bcast.
func (s *Sender) sealGroup() bool {
	// Close the group to later deltas while its writer drains the prefix.
	if s.group != nil {
		s.group.sealed = true
	}

	// Coalesce drops until the source produces a keyframe.
	if s.keyRequested || s.requestKeyframe == nil {
		return false
	}
	s.keyRequested = true
	return true
}

// _ is a type assertion.
var _ io.Closer = (*Sender)(nil)
