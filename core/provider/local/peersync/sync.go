// Package peersync keeps one account in sync with its peers.
package peersync

import (
	"context"
	"maps"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// Sync runs at most one generation at a time, each on one Session transport. A
// generation starts only after the one before it released everything, and ends
// with its transport.
//
// PeerSync.tla models the generations, their links and the transports.
type Sync struct {
	// ctx is the account's lifecycle, which bounds every generation.
	ctx context.Context
	// le is the logger.
	le *logrus.Entry
	// objects is the account's object list.
	objects ccontainer.Watchable[*sobject.SharedObjectList]
	// options is the account's part of the sync.
	options Options

	// bcast guards the fields below, and the fields of a Generation that say so.
	// It fires when any of them changes.
	bcast broadcast.Broadcast
	// cur is the current generation, Starting or Running, or nil.
	cur *Generation
	// last is the newest generation made, which the next one waits for, or nil.
	last *Generation
	// demand is the links the account wants.
	demand demand
	// enrolling are the Devices approved but not joined yet.
	enrolling map[peer.ID]struct{}
	// notNeeded is set while no peer holds the account's blocks. It is clear
	// while a generation is current.
	notNeeded bool
	// view is what block reads load. It is published under bcast.
	view atomic.Pointer[view]

	// serveMtx guards serve.
	serveMtx sync.RWMutex
	// serve is the mounted reads that answer the peers' requests, by bucket ID.
	serve map[string]*served
}

// New builds a sync that runs nothing until Start.
func New(ctx context.Context, le *logrus.Entry, objects ccontainer.Watchable[*sobject.SharedObjectList], options Options) *Sync {
	s := &Sync{
		ctx:       ctx,
		le:        le,
		objects:   objects,
		options:   options,
		demand:    newDemand(),
		enrolling: make(map[peer.ID]struct{}),
		serve:     make(map[string]*served),
	}
	s.view.Store(&view{})
	return s
}

// Start runs the sync on st and waits until it started. It joins the generation
// that already runs there, or replaces the one on another transport. Ending ctx
// ends the wait, not the sync, which runs until Stop, until st closes, or until
// the account's lifecycle ends.
func (s *Sync) Start(ctx context.Context, st *transport.SessionTransport) error {
	// Wait for the transport.
	if err := st.AwaitReady(ctx); err != nil {
		return err
	}

	// Join the current generation, or put a new one in its place.
	var g, prev *Generation
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Refuse once the account's lifecycle ended.
		if s.ctx.Err() != nil {
			return
		}
		if s.cur != nil && s.cur.transport == st {
			g = s.cur
			return
		}

		// Stop the generation it replaces, and publish the new one.
		s.stopLocked(s.cur, context.Canceled)
		g, prev = newGeneration(s.ctx, st), s.last
		s.cur, s.last, s.notNeeded = g, g, false
		s.publishLocked()
		broadcast()
		go s.run(g, prev)
	})
	if g == nil {
		return s.ctx.Err()
	}
	return s.awaitStart(ctx, g)
}

// Stop ends the current generation and waits until every generation released
// everything.
func (s *Sync) Stop() {
	var last *Generation
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.stopLocked(s.cur, context.Canceled)
		last = s.last
		broadcast()
	})
	if last != nil {
		<-last.stopped
	}
}

// Running returns whether a generation runs, and a channel closed at the next
// change.
func (s *Sync) Running() (bool, <-chan struct{}) {
	var running bool
	var wait <-chan struct{}
	s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		running, wait = s.cur != nil && s.cur.phase == phaseRunning, getWaitCh()
	})
	return running, wait
}

// RestartObject restarts the exchange of an object's state with its peers, and
// leaves everything else running. It reports whether the object was in sync.
func (s *Sync) RestartObject(soID string) bool {
	// Restart it under the lock, so it cannot be one of a stopped generation.
	var restarted bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if s.cur == nil || s.cur.phase != phaseRunning {
			return
		}
		if object := s.cur.objects[soID]; object != nil {
			restarted = object.restart()
		}
	})
	return restarted
}

// Exchanges returns the block exchange of each bucket by its ID, and a channel
// closed at the next change.
func (s *Sync) Exchanges() (map[string]*dex_solicit.Controller, <-chan struct{}) {
	var exchanges map[string]*dex_solicit.Controller
	var wait <-chan struct{}
	s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		wait = getWaitCh()
		if s.cur != nil {
			exchanges = maps.Clone(s.cur.exchanges)
		}
	})
	return exchanges, wait
}

// DialOwner dials an invitation's owner at a static address, so the join and
// the sync after it share one link. The address stays dialed while this
// generation runs, even if the join fails.
func (s *Sync) DialOwner(owner peer.ID, addr string) error {
	var g *Generation
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		g = s.cur
	})
	if g == nil {
		return errNotRunning
	}
	return g.udp.dialJoining(owner, addr)
}

// BeginEnrolling marks a Device approved whose invite it has not used yet. The
// Device dials the owner through that invite, so the owner must not dial first.
// The mark is kept in memory only, so after a restart the Device is dialed.
func (s *Sync) BeginEnrolling(device peer.ID) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.enrolling[device] = struct{}{}
		broadcast()
	})
}

// EndEnrolling clears the mark of a Device that joined.
func (s *Sync) EndEnrolling(device peer.ID) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		delete(s.enrolling, device)
		broadcast()
	})
}

// Enrolling reports whether a Device was approved but has not joined yet.
func (s *Sync) Enrolling(device peer.ID) bool {
	var enrolling bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		_, enrolling = s.enrolling[device]
	})
	return enrolling
}

// awaitStart waits until g started, and returns why when it did not.
func (s *Sync) awaitStart(ctx context.Context, g *Generation) error {
	for {
		// Read the phase and the channel that announces the next one.
		var p phase
		var err error
		var wait <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			p, err, wait = g.phase, g.err, getWaitCh()
		})
		if p != phaseStarting {
			return err
		}

		// Wait for the next phase.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

// stopLocked takes a live g out of use and cancels it. Its run goroutine then
// releases what it holds. The caller holds bcast and broadcasts.
func (s *Sync) stopLocked(g *Generation, err error) {
	// Leave one that already stops alone.
	if g == nil || !g.phase.live() {
		return
	}

	// Withdraw it from the reads before its stores go away.
	g.phase, g.err = phaseStopping, err
	g.cancel()
	if s.cur == g {
		s.cur = nil
		s.publishLocked()
	}
}

// run is the goroutine of g. It waits for prev, which is nil for the first
// generation, and then runs g until its context or its transport ends.
func (s *Sync) run(g, prev *Generation) {
	// Let the generation before it release everything first.
	if prev != nil {
		<-prev.stopped
	}

	// Run on the transport's bus, whose context ends when the transport closes.
	err := g.transport.WithChildBus(g.ctx, func(ctx context.Context, b bus.Bus) error {
		err := s.follow(ctx, g, b)
		s.stop(g, err)
		s.release(g)
		return err
	})

	// Record a generation whose transport closed before it began, too.
	s.stop(g, err)
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		g.phase = phaseStopped
		broadcast()
	})
	close(g.stopped)
}

// stop takes g out of use after it ended with err.
func (s *Sync) stop(g *Generation, err error) {
	if err == nil {
		err = context.Canceled
	}
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.stopLocked(g, err)
		broadcast()
	})
}

// follow starts g on b and then follows the object list until ctx ends.
func (s *Sync) follow(ctx context.Context, g *Generation, b bus.Bus) error {
	// Let callers add links from here on.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		g.bus = b
		broadcast()
	})

	// Start the listed objects and the account's services, and then the objects
	// listed meanwhile, so whoever waits for the start finds its object.
	list := s.objects.GetValue()
	if err := s.reconcile(ctx, g, list); err != nil {
		return err
	}
	if err := s.options.StartServices(ctx, g); err != nil {
		return errors.Wrap(err, "start account services")
	}
	for next := s.objects.GetValue(); next != list; next = s.objects.GetValue() {
		list = next
		if err := s.reconcile(ctx, g, list); err != nil {
			return err
		}
	}

	// Announce it, unless it was stopped meanwhile.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if g.phase == phaseStarting {
			g.phase = phaseRunning
			s.publishLocked()
			broadcast()
		}
	})

	// Follow the list.
	for {
		var err error
		list, err = s.objects.WaitValueChange(ctx, list, nil)
		if err != nil {
			return err
		}
		if err := s.reconcile(ctx, g, list); err != nil && ctx.Err() == nil {
			s.le.WithError(err).Warn("failed to synchronize added shared objects")
		}
	}
}
