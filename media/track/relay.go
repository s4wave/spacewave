package track

import (
	"context"
	"sync"
)

// Relay forwards the newest group's decodable prefix to one ordered consumer.
type Relay struct {
	// packets carries each accepted frame to the waiting consumer.
	packets chan *Packet
	// sender cuts a group whose consumer has fallen behind.
	sender *Sender

	// mtx serializes group selection and admission to the sender.
	mtx sync.Mutex
	// newest is the latest source group admitted to the relay.
	newest uint64

	// last is the last group delivered to the one consumer.
	last uint64
}

// NewRelay relays groups while ctx is live. window counts pending frames and
// the active handoff to the consumer.
func NewRelay(ctx context.Context, window int) (*Relay, error) {
	// Hand each frame to the consumer without an additional queue or encode.
	r := &Relay{packets: make(chan *Packet)}
	sender, err := NewSender(ctx, "", window, r.writeGroup, nil)
	if err != nil {
		return nil, err
	}
	sender.replaceKeyframe = true
	r.sender = sender
	return r, nil
}

// ReadGroup reads the newest source group until it ends or the relay cuts it.
// It can run concurrently for different groups on the same subscription.
func (r *Relay) ReadGroup(_ context.Context, group *GroupReader) {
	group.relayTo(r)
}

// ReadFrame takes the next frame or reports why ctx ended.
// Only keyframes carry the group's header.
// One consumer calls ReadFrame in delivery order.
func (r *Relay) ReadFrame(ctx context.Context) (*Packet, error) {
	for {
		// Retiring a writer can race with its final handoff. Only the newest
		// delivered group may contribute frames from that point on.
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case packet := <-r.packets:
			sequence := packet.Header.GetGroupSequence()
			if sequence >= r.last {
				r.last = sequence
				if !packet.Frame.GetKeyframe() {
					packet.Header = nil
				}
				return packet, nil
			}
		}
	}
}

// writeGroup retires a blocked handoff as soon as a newer group opens.
func (r *Relay) writeGroup(ctx context.Context, header *GroupHeader, drain func(func(*Frame) error) error) error {
	return drain(func(frame *Frame) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case r.packets <- &Packet{Header: header, Frame: frame}:
			return nil
		}
	})
}

// enqueue admits a complete frame of the current or a newer group.
func (r *Relay) enqueue(header *GroupHeader, frame *Frame) bool {
	// Hold the group ordering decision through the nonblocking queue append.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	sequence := header.GetGroupSequence()
	if sequence > r.newest || (sequence == r.newest && !frame.GetKeyframe()) {
		r.newest = sequence
		return r.sender.Send(header, frame)
	}
	return false
}

// stalledAt reports whether header's group is still the newest, and the number
// of frames that the consumer took is still taken.
func (r *Relay) stalledAt(header *GroupHeader, taken uint64) bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return header.GetGroupSequence() == r.newest &&
		r.sender.ctx.Err() == nil && r.sender.writtenFrames() == taken
}
