package s4wave_timeline_runner

import (
	"context"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
)

// SceneDeviceLeaseObserver watches a shared Device's standing TimelineRunService
// on behalf of one Scene, keeping the latest authoritative RunSnapshot and
// ControlLease available to that Scene and waking waiters on every change.
type SceneDeviceLeaseObserver struct {
	// sceneKey identifies the Scene displaying this Device's lease state.
	sceneKey string
	// deviceKey identifies the shared Device watched by this Scene.
	deviceKey string
	// client connects to the standing TimelineRunService owning the Device lease.
	client SRPCTimelineRunServiceClient

	// bcast guards snapshot and err and wakes WaitLease callers on updates.
	bcast broadcast.Broadcast
	// snapshot holds the newest RunSnapshot received from WatchRunState.
	snapshot *RunSnapshot
	// streamErr records the terminal WatchRunState error, if any.
	streamErr error
	// closed reports whether the watch loop has terminated.
	closed bool
}

// NewSceneDeviceLeaseObserver constructs an observer binding sceneKey to
// deviceKey's standing TimelineRunService client. Call Watch in a goroutine to
// stream live updates.
func NewSceneDeviceLeaseObserver(
	sceneKey, deviceKey string,
	client SRPCTimelineRunServiceClient,
) (*SceneDeviceLeaseObserver, error) {
	if sceneKey == "" {
		return nil, errors.New("scene key is required")
	}
	if deviceKey == "" {
		return nil, errors.New("device key is required")
	}
	if client == nil {
		return nil, errors.New("timeline run service client is required")
	}
	return &SceneDeviceLeaseObserver{
		sceneKey:  sceneKey,
		deviceKey: deviceKey,
		client:    client,
	}, nil
}

// SceneKey returns the Scene World object key associated with this observer.
func (o *SceneDeviceLeaseObserver) SceneKey() string {
	return o.sceneKey
}

// DeviceKey returns the shared Device World object key watched by this observer.
func (o *SceneDeviceLeaseObserver) DeviceKey() string {
	return o.deviceKey
}

// Snapshot returns a clone of the newest RunSnapshot observed for this Scene,
// or nil before the first snapshot arrives.
func (o *SceneDeviceLeaseObserver) Snapshot() *RunSnapshot {
	var snap *RunSnapshot
	o.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		snap = o.snapshot.CloneVT()
	})
	return snap
}

// Lease returns a clone of the newest ControlLease observed for this Scene,
// or nil before the first snapshot arrives.
func (o *SceneDeviceLeaseObserver) Lease() *ControlLease {
	var lease *ControlLease
	o.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if o.snapshot != nil {
			lease = o.snapshot.GetLease().CloneVT()
		}
	})
	return lease
}

// Watch subscribes to WatchRunState and updates the Scene's observed snapshot
// until ctx ends or the stream closes.
func (o *SceneDeviceLeaseObserver) Watch(ctx context.Context) error {
	// Open the authoritative WatchRunState stream for the shared Device.
	strm, err := o.client.WatchRunState(ctx, &WatchRunStateRequest{})
	if err != nil {
		o.markClosed(err)
		return err
	}

	// Stream every snapshot update into o.bcast until the stream ends.
	for {
		msg, recvErr := strm.Recv()
		if recvErr != nil {
			o.markClosed(recvErr)
			return recvErr
		}
		snap := msg.GetSnapshot()
		if snap == nil {
			continue
		}
		o.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			o.snapshot = snap.CloneVT()
			broadcast()
		})
	}
}

// WaitSnapshot blocks until pred returns true for the Scene's latest
// RunSnapshot, the watch closes, or ctx is canceled.
func (o *SceneDeviceLeaseObserver) WaitSnapshot(
	ctx context.Context,
	pred func(*RunSnapshot) bool,
) (*RunSnapshot, error) {
	for {
		// Check the latest snapshot and subscribe to changes in one lock hold.
		var (
			snap    *RunSnapshot
			closed  bool
			strmErr error
			waitCh  <-chan struct{}
		)
		o.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			snap = o.snapshot.CloneVT()
			closed = o.closed
			strmErr = o.streamErr
			waitCh = getWaitCh()
		})
		if snap != nil && pred(snap) {
			return snap, nil
		}
		if closed {
			if strmErr != nil {
				return nil, strmErr
			}
			return nil, context.Canceled
		}

		// Wait for the next snapshot broadcast or context cancellation.
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-waitCh:
		}
	}
}

// markClosed records stream termination and wakes any waiting callers.
func (o *SceneDeviceLeaseObserver) markClosed(err error) {
	o.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		o.closed = true
		o.streamErr = err
		broadcast()
	})
}
