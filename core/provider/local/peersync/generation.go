package peersync

import (
	"context"
	"maps"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
	"github.com/s4wave/spacewave/net/peer"
)

// phase is a generation's position in its lifecycle. It only moves forward.
type phase uint8

const (
	// phaseStarting waits for the generation before it, and then starts the
	// listed objects.
	phaseStarting phase = iota
	// phaseRunning follows the object list.
	phaseRunning
	// phaseStopping is canceled and releases what it holds.
	phaseStopping
	// phaseStopped released everything.
	phaseStopped
)

// live reports whether the generation starts or runs.
func (p phase) live() bool {
	return p < phaseStopping
}

// Generation is one run of the sync, on one transport.
type Generation struct {
	// ctx ends when the generation is stopped.
	ctx context.Context
	// cancel ends ctx. Only Sync.stopLocked calls it.
	cancel context.CancelFunc
	// transport is the transport it runs on.
	transport *transport.SessionTransport
	// stopped closes once it released everything.
	stopped chan struct{}
	// udp dials the peers with static addresses.
	udp *staticUDP

	// phase is its position in its lifecycle. Guarded by Sync.bcast.
	phase phase
	// err is why it stopped. Guarded by Sync.bcast.
	err error
	// bus is the transport's bus, or nil until it starts. Guarded by Sync.bcast.
	bus bus.Bus
	// links are its links to wanted peers. Guarded by Sync.bcast.
	links map[peer.ID]directive.Reference
	// stores read each bucket from the peers. Guarded by Sync.bcast.
	stores map[string]block.StoreOps
	// exchanges are the controllers behind stores. Guarded by Sync.bcast.
	exchanges map[string]*dex_solicit.Controller
	// objects are the objects it keeps in sync. Guarded by Sync.bcast, and
	// changed only by its run goroutine.
	objects map[string]*Object

	// workers are the account's routines. Only its run goroutine uses them.
	workers []*routine.RoutineContainer
	// releases end the controllers it started. Only its run goroutine uses them.
	releases []func()
}

// newGeneration returns a starting generation on st, which ends with ctx.
func newGeneration(ctx context.Context, st *transport.SessionTransport) *Generation {
	ctx, cancel := context.WithCancel(ctx)
	return &Generation{
		ctx:       ctx,
		cancel:    cancel,
		transport: st,
		stopped:   make(chan struct{}),
		udp:       &staticUDP{ctx: ctx, transport: st},
		links:     make(map[peer.ID]directive.Reference),
		stores:    make(map[string]block.StoreOps),
		exchanges: make(map[string]*dex_solicit.Controller),
		objects:   make(map[string]*Object),
	}
}

// PeerID returns the account's peer on the transport.
func (g *Generation) PeerID() peer.ID {
	return g.transport.GetPeerID()
}

// Transport returns the transport the generation runs on.
func (g *Generation) Transport() *transport.SessionTransport {
	return g.transport
}

// Bus returns the transport's bus. An Options function may call it, and the
// routines it returned.
func (g *Generation) Bus() bus.Bus {
	return g.bus
}

// Exchange returns the block exchange of a bucket, or nil when none started. An
// Options function may call it.
func (g *Generation) Exchange(bucketID string) *dex_solicit.Controller {
	return g.exchanges[bucketID]
}

// AddController runs ctrl on the bus until the generation stops. An Options
// function may call it.
func (g *Generation) AddController(ctx context.Context, ctrl controller.Controller) error {
	release, err := g.bus.AddController(ctx, ctrl, nil)
	if err != nil {
		return err
	}
	g.releases = append(g.releases, release)
	return nil
}

// AddWorker runs worker on ctx. The generation waits until it exited before it
// releases anything. An Options function may call it.
func (g *Generation) AddWorker(ctx context.Context, worker *routine.RoutineContainer) {
	g.workers = append(g.workers, worker)
	worker.SetContext(ctx, false)
}

// reconcile brings the links and objects of g in line with list. One object
// that fails does not hold back the others, and is tried again with the next
// list.
func (s *Sync) reconcile(ctx context.Context, g *Generation, list *sobject.SharedObjectList) error {
	// Stop what left the list, then link the wanted peers.
	s.removeMissing(g, list)
	s.dropMissingHolders(list)
	if err := s.linkWanted(ctx, g); err != nil {
		return errors.Wrap(err, "link the wanted peers")
	}
	if err := g.udp.dialListed(listedAddrs(s.le, list)); err != nil && ctx.Err() == nil {
		s.le.WithError(err).Warn("failed to start static udp transport")
	}

	// Start the exchange and the work of each new object.
	for _, entry := range list.GetSharedObjects() {
		soID := entry.GetRef().GetProviderResourceRef().GetId()
		bucketID := s.options.BucketID(entry.GetRef())
		if g.exchanges[bucketID] == nil {
			if err := s.startExchange(ctx, g, bucketID, soID); err != nil && ctx.Err() == nil {
				s.le.WithError(err).WithField("bucket-id", bucketID).Warn("failed to start dex solicit")
			}
		}
		if g.objects[soID] == nil && ctx.Err() == nil {
			if err := s.startObject(ctx, g, soID, entry); err != nil && ctx.Err() == nil {
				s.le.WithError(err).WithField("so-id", soID).Warn("failed to start so sync")
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// startExchange exchanges the blocks of a bucket with the peers of its object.
func (s *Sync) startExchange(ctx context.Context, g *Generation, bucketID, soID string) error {
	// Load the controller. One hop of forwarding lets a participant read a
	// writer's blocks through a peer both reach, without that peer copying them.
	ctrl, _, ref, err := loader.WaitExecControllerRunningTyped[*dex_solicit.Controller](
		ctx,
		g.bus,
		resolver.NewLoadControllerWithConfig(&dex_solicit.Config{
			BucketId:        bucketID,
			MaxForwardHops:  1,
			ProtocolContext: []byte(soID),
		}),
		nil,
	)
	if err != nil {
		return err
	}
	g.releases = append(g.releases, ref.Release)
	ctrl.SetLocalSource(func() block.StoreOps { return s.servedReads(bucketID) })

	// Read the bucket through it.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		g.exchanges[bucketID], g.stores[bucketID] = ctrl, dex_solicit.NewStore(ctrl)
		if s.cur == g {
			s.publishLocked()
		}
		broadcast()
	})
	return nil
}

// startObject starts the work of one object.
func (s *Sync) startObject(ctx context.Context, g *Generation, soID string, entry *sobject.SharedObjectListEntry) error {
	// Prepare it on a context that ends when it leaves the list.
	ctx, cancel := context.WithCancel(ctx)
	object, err := s.options.StartObject(ctx, g, entry)
	if err != nil {
		cancel()
		return err
	}

	// Run it.
	object.start(ctx, cancel)
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		g.objects[soID] = object
		broadcast()
	})
	return nil
}

// removeMissing stops the objects of g that left list.
func (s *Sync) removeMissing(g *Generation, list *sobject.SharedObjectList) {
	listed := listedIDs(list)
	var removed []*Object
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		for soID, object := range g.objects {
			if _, ok := listed[soID]; !ok {
				removed = append(removed, object)
				delete(g.objects, soID)
			}
		}
		if len(removed) != 0 {
			broadcast()
		}
	})
	stopObjects(removed, nil, func() {})
}

// release releases everything g holds. Its run goroutine calls it once g was
// stopped, so nothing adds a link any more.
func (s *Sync) release(g *Generation) {
	// Take the links and the objects.
	var refs []directive.Reference
	var objects []*Object
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		refs, objects = slices.Collect(maps.Values(g.links)), slices.Collect(maps.Values(g.objects))
		clear(g.links)
		clear(g.objects)
	})

	// Release what the routines use only after the last of them exited.
	stopObjects(objects, g.workers, func() {
		releaseRefs(refs)
		for _, release := range g.releases {
			release()
		}
	})
}
