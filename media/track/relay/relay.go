package track_relay

import (
	"context"
	"io"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/media/track"
	track_client "github.com/s4wave/spacewave/media/track/client"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/sirupsen/logrus"
)

// upstreamRetryDelay is how long the relay waits before resubscribing to an
// upstream track that ended or failed while downstream viewers are waiting.
const upstreamRetryDelay = time.Second

// Source is a demand-driven track.Source that subscribes to one upstream track
// only while at least one downstream viewer is connected, forwarding each
// compressed packet with zero decode or re-encode.
type Source struct {
	// le reports upstream subscription retries.
	le *logrus.Entry
	// b is the Session bus used to subscribe upstream.
	b bus.Bus
	// localPeer is this relay's Session peer ID.
	localPeer peer.ID
	// upstreamPeer is the upstream track's peer ID.
	upstreamPeer peer.ID
	// upstreamProtocol is the upstream track's control protocol.
	upstreamProtocol protocol.ID
	// window bounds pending frames held from the upstream subscription.
	window int

	// packets delivers upstream frames directly to ReadFrame.
	packets chan *track.Packet
	// bcast guards active, closed, and upstreamCancel.
	bcast broadcast.Broadcast
	// active reports whether at least one downstream viewer is subscribed.
	active bool
	// closed reports whether Close has been called.
	closed bool
	// upstreamCancel cancels the active upstream subscription goroutine.
	upstreamCancel context.CancelFunc
	// done closes when the background manager exits.
	done chan struct{}
	// stopMgr cancels the background manager context.
	stopMgr context.CancelFunc
}

// NewSource constructs a demand-driven passthrough source for one upstream track.
func NewSource(
	le *logrus.Entry,
	b bus.Bus,
	localPeer, upstreamPeer peer.ID,
	upstreamProtocol protocol.ID,
	window int,
) *Source {
	// Default to a 1-frame window so keyframes pace without queuing stale frames.
	if window <= 0 {
		window = 1
	}

	// Start the background manager that ties the upstream subscription to demand.
	mgrCtx, stopMgr := context.WithCancel(context.Background())
	s := &Source{
		le:               le,
		b:                b,
		localPeer:        localPeer,
		upstreamPeer:     upstreamPeer,
		upstreamProtocol: upstreamProtocol,
		window:           window,
		packets:          make(chan *track.Packet),
		done:             make(chan struct{}),
		stopMgr:          stopMgr,
	}
	go s.manageUpstream(mgrCtx)
	return s
}

// CanRequestKeyframe reports false: the relay forwards upstream keyframes as they arrive.
func (s *Source) CanRequestKeyframe() bool {
	return false
}

// RequestKeyframe is a no-op because the relay does not encode frames.
func (s *Source) RequestKeyframe() {}

// SetActive starts or stops the upstream subscription as downstream viewer
// demand crosses zero.
func (s *Source) SetActive(active bool) {
	// Update demand state and cancel any active upstream when demand drops to zero.
	var cancel context.CancelFunc
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if s.closed || s.active == active {
			return
		}
		s.active = active
		if !active {
			cancel, s.upstreamCancel = s.upstreamCancel, nil
		}
		broadcast()
	})
	if cancel != nil {
		cancel()
	}
}

// ReadFrame blocks until an upstream frame arrives or ctx/source ends.
func (s *Source) ReadFrame(ctx context.Context) (*track.GroupHeader, *track.Frame, error) {
	// Deliver each upstream packet without copying or decoding its payload.
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-s.done:
		return nil, nil, io.EOF
	case pkt := <-s.packets:
		return pkt.Header, pkt.Frame, nil
	}
}

// Close stops the upstream subscription and releases the background manager.
func (s *Source) Close() error {
	// Mark closed and cancel any live upstream subscription.
	var cancel context.CancelFunc
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Transition to closed once and detach the active upstream cancel func.
		if s.closed {
			return
		}
		s.closed = true
		s.active = false
		cancel, s.upstreamCancel = s.upstreamCancel, nil
		broadcast()
	})
	if cancel != nil {
		cancel()
	}

	// Stop the manager goroutine and wait for it to exit.
	s.stopMgr()
	<-s.done
	return nil
}

// manageUpstream keeps one upstream track subscription running while active is
// true, and tears it down immediately when active becomes false.
func (s *Source) manageUpstream(ctx context.Context) {
	defer close(s.done)

	// Wait for demand, run one upstream subscription, and retry while demanded.
	for {
		if !s.waitActive(ctx) {
			return
		}
		if s.upstreamPeer == "" || s.upstreamProtocol == "" {
			if !s.waitInactiveOrDone(ctx) {
				return
			}
			continue
		}

		// Subscribe upstream until demand drops, ctx ends, or upstream disconnects.
		subCtx, subCancel := context.WithCancel(ctx)
		stillActive := false
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if s.active && !s.closed {
				s.upstreamCancel = subCancel
				stillActive = true
			}
		})
		if !stillActive {
			subCancel()
			continue
		}

		err := track_client.Subscribe(
			subCtx, s.b, s.localPeer, s.upstreamPeer, s.upstreamProtocol, s.window,
			func(stream.Stream) error { return nil },
			func(pkt *track.Packet) error {
				select {
				case <-subCtx.Done():
					return subCtx.Err()
				case s.packets <- pkt:
					return nil
				}
			},
		)
		s.clearUpstreamCancel(subCancel)
		subCancel()

		// Back off briefly before retrying if downstream viewers are still waiting.
		if subCtx.Err() != nil || ctx.Err() != nil {
			continue
		}
		if err != nil {
			s.le.WithError(err).Debug("upstream track relay subscription ended, retrying")
		}
		select {
		case <-ctx.Done():
			return
		//gostyle:timer backoff
		case <-time.After(upstreamRetryDelay):
		}
	}
}

// waitActive blocks until active becomes true or ctx/source closes.
func (s *Source) waitActive(ctx context.Context) bool {
	for {
		var active, closed bool
		var waitCh <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			active, closed, waitCh = s.active, s.closed, getWaitCh()
		})
		if closed {
			return false
		}
		if active {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-waitCh:
		}
	}
}

// waitInactiveOrDone blocks while an unconfigured relay stays active.
func (s *Source) waitInactiveOrDone(ctx context.Context) bool {
	for {
		var active, closed bool
		var waitCh <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			active, closed, waitCh = s.active, s.closed, getWaitCh()
		})
		if closed {
			return false
		}
		if !active {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-waitCh:
		}
	}
}

// clearUpstreamCancel clears upstreamCancel under lock when subCancel exits.
func (s *Source) clearUpstreamCancel(subCancel context.CancelFunc) {
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if s.upstreamCancel != nil {
			s.upstreamCancel = nil
		}
	})
	_ = subCancel
}

// _ is a type assertion.
var (
	_ track.Source            = (*Source)(nil)
	_ track.DemandAwareSource = (*Source)(nil)
)
