package s4wave_timeline

import (
	"context"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// ErrStaleRevision indicates a conditional Timeline edit targeted a revision
// that no longer matches the object's current revision in World.
var ErrStaleRevision = errors.New("timeline revision is stale")

// Validate requires the object key, name, valid timebase, optional safety
// bounds, and timestamp.
func (o *CreateTimelineOp) Validate() error {
	// Require object key, name, and SMPTE timebase.
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if len(o.GetName()) == 0 {
		return errors.New("timeline name is empty")
	}
	if err := o.GetTimebase().Validate(); err != nil {
		return err
	}

	// Validate optional safety bounds and require a valid timestamp.
	if bounds := o.GetSafetyBounds(); bounds.SizeVT() != 0 {
		if err := bounds.Validate(); err != nil {
			return err
		}
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp creates a spacewave/timeline World object and sets its type.
func (o *CreateTimelineOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	// Validate the request before mutating World state.
	if err := o.Validate(); err != nil {
		return false, err
	}

	// Build the initial Timeline block and create the typed World object.
	tl := &Timeline{
		Name:         o.GetName(),
		Timebase:     o.GetTimebase().CloneVT(),
		SafetyBounds: o.GetSafetyBounds().CloneVT(),
		CreatedAt:    o.GetTimestamp().CloneVT(),
		UpdatedAt:    o.GetTimestamp().CloneVT(),
	}
	return false, createTypedTimeline(ctx, ws, o.GetObjectKey(), tl)
}

// Validate requires the object key, a valid Segment, and a valid timestamp.
func (o *PutSegmentOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if err := o.GetSegment().Validate(); err != nil {
		return err
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp atomically inserts or replaces the Segment on the Timeline.
func (o *PutSegmentOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return mutateTimeline(ctx, ws, o.GetObjectKey(), o.GetTimestamp(), func(tl *Timeline) error {
		tl.PutSegment(o.GetSegment().CloneVT())
		return nil
	})
}

// Validate requires the object key, segment id, and timestamp.
func (o *DeleteSegmentOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if len(o.GetSegmentId()) == 0 {
		return errors.New("segment id is empty")
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp atomically removes the named Segment from the Timeline.
func (o *DeleteSegmentOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return mutateTimeline(ctx, ws, o.GetObjectKey(), o.GetTimestamp(), func(tl *Timeline) error {
		if !tl.DeleteSegment(o.GetSegmentId()) {
			return world.NewOpRefusedError(errors.Errorf("timeline segment %q not found", o.GetSegmentId()))
		}
		return nil
	})
}

// Validate requires the object key, a valid Track, and a valid timestamp.
func (o *PutTrackOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if err := o.GetTrack().Validate(); err != nil {
		return err
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp atomically inserts or replaces the Track on the Timeline,
// refusing the edit when expected_revision is non-zero and does not match the
// object's current revision.
func (o *PutTrackOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	// Validate the request before inspecting or mutating World state.
	if err := o.Validate(); err != nil {
		return false, err
	}

	// Enforce the optimistic revision check inside the write transaction.
	return mutateTimelineChecked(ctx, ws, o.GetObjectKey(), o.GetExpectedRevision(), o.GetTimestamp(), func(tl *Timeline) error {
		tl.PutTrack(o.GetTrack().CloneVT())
		return nil
	})
}

// Validate requires the object key, track id, and timestamp.
func (o *DeleteTrackOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if len(o.GetTrackId()) == 0 {
		return errors.New("track id is empty")
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp atomically removes the named Track from the Timeline.
func (o *DeleteTrackOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return mutateTimeline(ctx, ws, o.GetObjectKey(), o.GetTimestamp(), func(tl *Timeline) error {
		if !tl.DeleteTrack(o.GetTrackId()) {
			return world.NewOpRefusedError(errors.Errorf("timeline track %q not found", o.GetTrackId()))
		}
		return nil
	})
}

// Validate requires the object key, track id, non-empty clip with id, and
// timestamp.
func (o *PutClipOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if len(o.GetTrackId()) == 0 {
		return errors.New("track id is empty")
	}
	if o.GetClip().SizeVT() == 0 || len(o.GetClip().GetId()) == 0 {
		return errors.New("clip id is empty")
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp atomically inserts or replaces the Clip on the target Track.
func (o *PutClipOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return mutateTimeline(ctx, ws, o.GetObjectKey(), o.GetTimestamp(), func(tl *Timeline) error {
		if putErr := tl.PutClip(o.GetTrackId(), o.GetClip().CloneVT()); putErr != nil {
			return world.NewOpRefusedError(putErr)
		}
		return nil
	})
}

// Validate requires the object key, track id, clip id, and timestamp.
func (o *DeleteClipOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if len(o.GetTrackId()) == 0 {
		return errors.New("track id is empty")
	}
	if len(o.GetClipId()) == 0 {
		return errors.New("clip id is empty")
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp atomically deletes the Clip from the target Track.
func (o *DeleteClipOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return mutateTimeline(ctx, ws, o.GetObjectKey(), o.GetTimestamp(), func(tl *Timeline) error {
		if delErr := tl.DeleteClip(o.GetTrackId(), o.GetClipId()); delErr != nil {
			return world.NewOpRefusedError(delErr)
		}
		return nil
	})
}

// Validate requires the object key, valid safety bounds when set, and
// timestamp.
func (o *SetSafetyBoundsOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if bounds := o.GetSafetyBounds(); bounds.SizeVT() != 0 {
		if err := bounds.Validate(); err != nil {
			return err
		}
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp atomically updates or clears SafetyBounds on the Timeline.
func (o *SetSafetyBoundsOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return mutateTimeline(ctx, ws, o.GetObjectKey(), o.GetTimestamp(), func(tl *Timeline) error {
		if bounds := o.GetSafetyBounds(); bounds.SizeVT() != 0 {
			tl.SafetyBounds = bounds.CloneVT()
		} else {
			tl.SafetyBounds = nil
		}
		return nil
	})
}

// Validate requires the object key, valid beat markers, and timestamp.
func (o *PutBeatMarkersOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	for _, bm := range o.GetBeatMarkers() {
		if err := bm.Validate(); err != nil {
			return err
		}
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp atomically replaces the beat markers on the Timeline.
func (o *PutBeatMarkersOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return mutateTimeline(ctx, ws, o.GetObjectKey(), o.GetTimestamp(), func(tl *Timeline) error {
		markers := make([]*BeatMarker, len(o.GetBeatMarkers()))
		for i, bm := range o.GetBeatMarkers() {
			markers[i] = bm.CloneVT()
		}
		tl.BeatMarkers = markers
		return nil
	})
}

// ReadTimeline reads and unmarshals the Timeline block stored at objectKey.
func ReadTimeline(ctx context.Context, ws world.WorldState, objectKey string) (*Timeline, error) {
	// Verify the object exists and is a Timeline.
	if err := world_types.CheckObjectType(ctx, ws, objectKey, TimelineTypeID); err != nil {
		return nil, err
	}
	objState, found, err := ws.GetObject(ctx, objectKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.Errorf("timeline %q not found", objectKey)
	}

	// Unmarshal the Timeline block from the object state.
	var tl *Timeline
	_, _, err = world.AccessObjectState(ctx, objState, false, func(bcs *block.Cursor) error {
		var unmarshalErr error
		tl, unmarshalErr = UnmarshalTimeline(ctx, bcs)
		return unmarshalErr
	})
	if err != nil {
		return nil, err
	}
	if tl == nil {
		return nil, errors.Errorf("timeline %q block missing", objectKey)
	}
	return tl, nil
}

// createTypedTimeline creates a new World object holding tl and assigns
// TimelineTypeID.
func createTypedTimeline(ctx context.Context, ws world.WorldState, key string, tl *Timeline) error {
	createdObject, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
		bcs.SetBlock(tl, true)
		return nil
	})
	world.ReleaseObjectState(createdObject)
	if err != nil {
		return err
	}
	return world_types.SetObjectType(ctx, ws, key, TimelineTypeID)
}

// mutateTimeline loads the Timeline at key, runs fn under write access, stamps
// UpdatedAt, and writes the updated block back atomically.
func mutateTimeline(
	ctx context.Context,
	ws world.WorldState,
	key string,
	ts *timestamppb.Timestamp,
	fn func(tl *Timeline) error,
) (sysErr bool, err error) {
	return mutateTimelineChecked(ctx, ws, key, 0, ts, fn)
}

// mutateTimelineChecked loads the Timeline at key, optionally enforces
// expectedRev against the object's current revision before mutating, runs fn
// under write access, stamps UpdatedAt, and writes the updated block back
// atomically.
func mutateTimelineChecked(
	ctx context.Context,
	ws world.WorldState,
	key string,
	expectedRev uint64,
	ts *timestamppb.Timestamp,
	fn func(tl *Timeline) error,
) (sysErr bool, err error) {
	// Require the target object to be an existing Timeline.
	if err := world_types.CheckObjectType(ctx, ws, key, TimelineTypeID); err != nil {
		return !world.IsOpRefusedError(err), err
	}

	// Check expectedRev against the current World object revision before reading
	// or mutating the block so concurrent edits never overwrite each other.
	if expectedRev > 0 {
		rev, revFound, revErr := world.GetObjectRev(ctx, ws, key)
		if revErr != nil {
			return true, revErr
		}
		if !revFound {
			return false, world.NewOpRefusedError(errors.Errorf("timeline %q not found", key))
		}
		if rev != expectedRev {
			return false, world.NewOpRefusedError(errors.Wrapf(ErrStaleRevision, "timeline %q is at revision %d, expected %d", key, rev, expectedRev))
		}
	}

	// Load the target Timeline object state for block mutation.
	objState, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return true, err
	}
	if !found {
		return false, world.NewOpRefusedError(errors.Errorf("timeline %q not found", key))
	}

	// Decode the Timeline block, apply fn, and write the new block.
	_, _, err = world.AccessObjectState(ctx, objState, true, func(bcs *block.Cursor) error {
		// Decode the Timeline block and refuse missing or corrupt payloads.
		tl, unmarshalErr := UnmarshalTimeline(ctx, bcs)
		if unmarshalErr != nil {
			return world.RefuseDecodeError(unmarshalErr)
		}
		if tl == nil {
			return world.NewOpRefusedError(errors.New("timeline block missing on object"))
		}

		// Apply the mutation, stamp UpdatedAt, and persist the block.
		if applyErr := fn(tl); applyErr != nil {
			return applyErr
		}
		tl.UpdatedAt = ts.CloneVT()
		bcs.SetBlock(tl, true)
		return nil
	})
	if err != nil {
		return !world.IsOpRefusedError(err), err
	}
	return false, nil
}

// _ is a type assertion.
var (
	_ world.Operation = (*CreateTimelineOp)(nil)
	_ world.Operation = (*PutSegmentOp)(nil)
	_ world.Operation = (*DeleteSegmentOp)(nil)
	_ world.Operation = (*PutTrackOp)(nil)
	_ world.Operation = (*DeleteTrackOp)(nil)
	_ world.Operation = (*PutClipOp)(nil)
	_ world.Operation = (*DeleteClipOp)(nil)
	_ world.Operation = (*SetSafetyBoundsOp)(nil)
	_ world.Operation = (*PutBeatMarkersOp)(nil)
)
