package device_flowgraph

import (
	"context"
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// ForgeWorkerWatch holds, for each Space World this Device serves, the Forge
// Worker declaration of its accepted forge-worker node, the key of the Device
// that hosts it and the image signers the Device's policy approves. Each Space's Reconciler sets its own World's value.
// The Worker of that World reads it. Each change to a World's value takes the
// next revision of one counter shared by every World, so a revision never
// repeats for a World even after its value returns to empty.
//
// It also holds the host reclaim hold, which applies to every World, including
// one that no Reconciler serves. A change of the hold is a change to every
// World's value.
type ForgeWorkerWatch struct {
	// bcast guards the fields below and wakes watchers after every change.
	bcast broadcast.Broadcast
	// revision is the last revision assigned to any World's value. The empty
	// value of a World never set has revision one.
	revision uint64
	// worlds holds the value of each World set at least once, by engine ID.
	worlds map[string]*forgeWorkerValue
	// hold is the host reclaim hold.
	hold device_reclaim.HoldState
	// holdRevision is the revision of the last change to hold, or zero.
	holdRevision uint64
}

// forgeWorkerValue is one World's declaration and its revision.
type forgeWorkerValue struct {
	// revision is the revision of the last change to this value.
	revision uint64
	// deviceKey is the object key of the Device in this World.
	deviceKey string
	// declaration is the accepted declaration, or nil while no node is accepted.
	declaration *s4wave_device.ForgeWorkerDeclaration
	// imageSigners are the peer IDs the Device's policy approves for the Space.
	imageSigners []string
}

// NewForgeWorkerWatch constructs a ForgeWorkerWatch declaring no Worker in
// any World.
func NewForgeWorkerWatch() *ForgeWorkerWatch {
	return &ForgeWorkerWatch{revision: 1, worlds: make(map[string]*forgeWorkerValue)}
}

// Set replaces the value of the World engineID, and wakes the watchers when it
// changed. A nil declaration declares no Worker. imageSigners must come from the
// Device's policy.
func (w *ForgeWorkerWatch) Set(engineID, deviceKey string, declaration *s4wave_device.ForgeWorkerDeclaration, imageSigners []string) {
	w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Ignore a value the watchers already hold.
		current := w.worlds[engineID]
		if current == nil {
			current = &forgeWorkerValue{revision: 1}
		}
		if deviceKey == current.deviceKey && declaration.EqualVT(current.declaration) && slices.Equal(imageSigners, current.imageSigners) {
			return
		}

		// Record the change under the next revision and wake the watchers.
		w.revision++
		w.worlds[engineID] = &forgeWorkerValue{
			revision:     w.revision,
			deviceKey:    deviceKey,
			declaration:  declaration.CloneVT(),
			imageSigners: slices.Clone(imageSigners),
		}
		broadcast()
	})
}

// SetHold replaces the host reclaim hold and wakes the watchers of every World
// when it changed.
func (w *ForgeWorkerWatch) SetHold(hold device_reclaim.HoldState) {
	w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if hold == w.hold {
			return
		}
		w.revision++
		w.hold, w.holdRevision = hold, w.revision
		broadcast()
	})
}

// Hold returns the host reclaim hold.
func (w *ForgeWorkerWatch) Hold() device_reclaim.HoldState {
	var hold device_reclaim.HoldState
	w.bcast.HoldLock(func(func(), func() <-chan struct{}) { hold = w.hold })
	return hold
}

// WaitHold returns the host reclaim hold once it differs from last.
func (w *ForgeWorkerWatch) WaitHold(ctx context.Context, last device_reclaim.HoldState) (device_reclaim.HoldState, error) {
	for {
		// Read the hold with the channel of its next change.
		var hold device_reclaim.HoldState
		var waitCh <-chan struct{}
		w.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			hold, waitCh = w.hold, getWaitCh()
		})
		if hold != last {
			return hold, nil
		}

		// Wait for the change.
		select {
		case <-ctx.Done():
			return hold, ctx.Err()
		case <-waitCh:
		}
	}
}

// WaitForgeWorker returns the value of the World engineID once its revision
// differs from last. A zero last returns the current value at once. The
// declaration is empty while the World declares no Worker.
func (w *ForgeWorkerWatch) WaitForgeWorker(ctx context.Context, engineID string, last uint64) (*sdk_plugin_host.WatchForgeWorkerResponse, error) {
	for {
		// Read the World's value, or the empty value of a World never set, and
		// the hold on the computer.
		value := &forgeWorkerValue{revision: 1}
		var hold device_reclaim.HoldState
		var revision uint64
		var waitCh <-chan struct{}
		w.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			if current := w.worlds[engineID]; current != nil {
				value = current
			}
			hold, revision = w.hold, max(value.revision, w.holdRevision)
			waitCh = getWaitCh()
		})

		// Return a changed value, or wait for the next change.
		if revision != last {
			data, err := value.declaration.MarshalVT()
			if err != nil {
				return nil, errors.Wrap(err, "encode forge worker declaration")
			}
			return &sdk_plugin_host.WatchForgeWorkerResponse{
				Declaration:     data,
				DeviceObjectKey: value.deviceKey,
				Revision:        revision,
				ImageSignerIds:  slices.Clone(value.imageSigners),
				HostHeld:        hold.Held,
				HostHoldId:      hold.HoldID,
			}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waitCh:
		}
	}
}
