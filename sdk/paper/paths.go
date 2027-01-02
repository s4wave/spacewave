package s4wave_paper

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/paper"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

const (
	// answerTime is how long a job waits for the first usable path. A Device
	// searches its network for three seconds before it reports that a machine
	// is missing.
	answerTime = 5 * time.Second
	// settleTime is how long a job with a usable path waits for a better one,
	// so a Device that is off delays no job for longer.
	settleTime = time.Second
)

// pathBackoff spaces the tries to reach a Device that failed to answer.
var pathBackoff = &backoff.Backoff{
	BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
	Exponential: &backoff.Exponential{InitialInterval: 500, MaxInterval: 15000, Multiplier: 2},
}

// machine is a Printer or Scanner object as one viewer's Session reaches it. S
// is the status of its kind of equipment.
type machine[S paper.Status[S]] struct {
	// b resolves the transport of the viewer's Session.
	b bus.Bus
	// ws is the viewer's granted World state.
	ws world.WorldState
	// sessionPeer is the viewer's Session identity.
	sessionPeer peer.ID
	// key is the object key.
	key string
	// watch asks a Device for the status of the equipment with an ID until ctx
	// ends. It reports a zero S when the Device does not find it.
	watch func(ctx context.Context, client srpc.Client, equipmentID string, report func(S)) error
}

// pathKey identifies one Connection and what it says.
type pathKey struct {
	// connection is the object key of the Connection.
	connection string
	// device is the object key of its Device.
	device string
	// equipmentID is the ID the Device knows the machine by.
	equipmentID string
}

// path is the live state of one Connection.
type path[S paper.Status[S]] struct {
	pathKey
	// device is the Device's availability, or nil until it is read.
	device *s4wave_device.DeviceAvailability
	// endpoint is where the Device serves its equipment, or zero while the
	// Device shares none.
	endpoint s4wave_device.Endpoint
	// status is what the Device reports, or a zero S.
	status S
	// answered is set once the Device reported a status or failed to, and for a
	// Device that shares no equipment.
	answered bool
	// err is why the Device gives no status.
	err error
}

// usable reports whether the Device reaches the machine now.
func (p *path[S]) usable(state func(S) paper.State) bool {
	return p.status.GetIdentity().GetId() != "" && state(p.status) != paper.State_STATE_UNREACHABLE
}

// message returns the path without its status.
func (p *path[S]) message() *Path {
	out := &Path{ConnectionObjectKey: p.connection, Device: p.device}
	switch {
	case p.err != nil:
		out.Error = p.err.Error()
	case p.answered && p.endpoint != (s4wave_device.Endpoint{}) && p.status.GetIdentity().GetId() == "":
		out.Error = paper.ErrNotFound.Error()
	}
	return out
}

// comparePaths orders the best path first: the one whose machine is ready, then
// the one with the nearest Device.
func comparePaths[S paper.Status[S]](state func(S) paper.State) func(a, b *path[S]) int {
	rank := func(p *path[S]) int {
		if !p.usable(state) {
			return 4
		}
		switch state(p.status) {
		case paper.State_STATE_IDLE:
			return 0
		case paper.State_STATE_BUSY:
			return 1
		case paper.State_STATE_STOPPED:
			return 3
		default:
			return 2
		}
	}
	return func(a, b *path[S]) int {
		return cmp.Or(
			cmp.Compare(rank(a), rank(b)),
			cmp.Compare(a.device.GetLinkPathClass(), b.device.GetLinkPathClass()),
			cmp.Compare(a.connection, b.connection),
		)
	}
}

// follow reports every path to the machine, best first, each time one changes.
// It calls emit only after it read the Connections, so an empty report means
// that no Device reaches the machine. state reads the State of a status.
func (m *machine[S]) follow(ctx context.Context, state func(S) paper.State, emit func([]*path[S]) error) error {
	// Keep the live state of each Connection, copied before each change.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var bcast broadcast.Broadcast
	var paths map[pathKey]*path[S]
	update := func(key pathKey, change func(p *path[S])) {
		bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			if current := paths[key]; current != nil {
				next := *current
				change(&next)
				paths[key] = &next
				broadcast()
			}
		})
	}

	// Follow each Connection on its own.
	followers := keyed.NewKeyed(func(key pathKey) (keyed.Routine, struct{}) {
		return func(ctx context.Context) error {
			return m.followPath(ctx, key, func(change func(p *path[S])) { update(key, change) })
		}, struct{}{}
	}, keyed.WithRetry[pathKey, struct{}](pathBackoff))
	followers.SetContext(ctx, true)
	defer followers.ClearContext()

	// Add and drop Connections as the graph changes.
	watched := make(chan error, 1)
	go func() {
		watched <- world.WatchView(ctx, m.ws, func(ctx context.Context, ws world.WorldState) error {
			// Read the Connections of the machine.
			connections, err := ListConnections(ctx, ws, m.key)
			if err != nil {
				return err
			}

			// Keep the state of those that stay, and follow the new ones.
			next := make(map[pathKey]*path[S], len(connections))
			keys := make([]pathKey, 0, len(connections))
			bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
				for _, entry := range connections {
					key := pathKey{entry.Key, entry.Connection.GetDeviceObjectKey(), entry.Connection.GetEquipmentId()}
					keys = append(keys, key)
					if next[key] = paths[key]; next[key] == nil {
						next[key] = &path[S]{pathKey: key}
					}
				}
				paths = next
				broadcast()
			})
			followers.SyncKeys(keys, false)
			return nil
		})
	}()

	// Report the sorted paths on each change.
	for {
		var all []*path[S]
		var changed <-chan struct{}
		loaded := false
		bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			all, loaded, changed = slices.Collect(maps.Values(paths)), paths != nil, getWaitCh()
		})
		if loaded {
			slices.SortFunc(all, comparePaths(state))
			if err := emit(all); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-watched:
			return err
		case <-changed:
		}
	}
}

// followPath keeps one path current until ctx ends.
func (m *machine[S]) followPath(ctx context.Context, key pathKey, update func(change func(p *path[S]))) error {
	// Ask for the status while the Device has an endpoint, even while it is
	// offline: the open question is what makes the Session link to it.
	status := routine.NewStateRoutineContainer(func(a, b s4wave_device.Endpoint) bool { return a == b }, routine.WithRetry(pathBackoff))
	status.SetStateRoutine(func(ctx context.Context, endpoint s4wave_device.Endpoint) error {
		err := endpoint.Call(ctx, m.b, m.sessionPeer, func(ctx context.Context, client srpc.Client) error {
			return m.watch(ctx, client, key.equipmentID, func(status S) {
				update(func(p *path[S]) { p.status, p.answered, p.err = status, true, nil })
			})
		})
		if ctx.Err() == nil {
			update(func(p *path[S]) {
				var none S
				p.status, p.answered, p.err = none, true, err
			})
		}
		return err
	})
	status.SetContext(ctx, true)
	defer status.ClearContext()

	// Follow the Device and address the equipment it shares.
	return s4wave_device.WatchDeviceAvailability(ctx, m.b, m.sessionPeer, m.ws, key.device, func(device *s4wave_device.DeviceAvailability) error {
		// Read where the Device serves its equipment.
		var endpoint s4wave_device.Endpoint
		if capability := device.GetDevice().FindSelectablePaper(); capability != nil {
			endpoint, _ = s4wave_device.NewEndpoint(device.GetDevice(), capability)
		}

		// Forget the old status with the old endpoint.
		update(func(p *path[S]) {
			if p.endpoint != endpoint || p.device == nil {
				var none S
				p.status, p.err, p.answered = none, nil, endpoint == (s4wave_device.Endpoint{})
			}
			p.device, p.endpoint = device, endpoint
		})
		status.SetState(endpoint)
		return nil
	})
}

// use does one job over the best path. It calls try with a client for each
// usable path that accept takes, best first. try reports whether its Device
// took the job. Once one did, use returns its result and tries no other. A
// Device waits for the document before it prints, so nothing prints twice. It
// scans as soon as it is ready, so a scan whose link drops before that report
// arrives can start again on the next path.
func (m *machine[S]) use(
	ctx context.Context,
	state func(S) paper.State,
	accept func(status S) error,
	try func(ctx context.Context, client srpc.Client, equipmentID string) (taken bool, err error),
) error {
	// Order the paths that work now.
	paths, err := m.choose(ctx, state)
	if err != nil {
		return err
	}

	// Try each path until a Device takes the job, keeping the reason the best
	// one failed.
	firstErr := errors.New("no Device can reach it now: check that it is on, and that a Device on its network is online")
	for i, p := range paths {
		taken := false
		err := accept(p.status)
		if err == nil {
			err = p.endpoint.Call(ctx, m.b, m.sessionPeer, func(ctx context.Context, client srpc.Client) (err error) {
				taken, err = try(ctx, client, p.equipmentID)
				return err
			})
		}
		if taken || err == nil || ctx.Err() != nil {
			return err
		}
		if i == 0 {
			firstErr = err
		}
	}
	return firstErr
}

// choose returns the usable paths, best first. It waits until every path is
// known, bounded by answerTime and by settleTime after the first usable one.
func (m *machine[S]) choose(ctx context.Context, state func(S) paper.State) ([]*path[S], error) {
	// Collect the paths until the wait ends. Its end keeps the ones known.
	waitCtx, stop := context.WithTimeout(ctx, answerTime)
	defer stop()
	var paths []*path[S]
	settling := false
	err := m.follow(waitCtx, state, func(all []*path[S]) error {
		paths = all
		if !slices.ContainsFunc(all, func(p *path[S]) bool { return !p.answered }) {
			stop()
		}
		if !settling && len(all) != 0 && all[0].usable(state) {
			settling = true
			time.AfterFunc(settleTime, stop) //gostyle:timer deadline
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if waitCtx.Err() == nil {
		return nil, err
	}

	// Drop the paths that reach nothing.
	return slices.DeleteFunc(paths, func(p *path[S]) bool { return !p.usable(state) }), nil
}
