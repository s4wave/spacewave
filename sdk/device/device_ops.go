package s4wave_device

import (
	"context"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// NewRetireDeviceOp constructs a RetireDeviceOp for the target Device object.
func NewRetireDeviceOp(objKey string, ts time.Time) *RetireDeviceOp {
	return &RetireDeviceOp{
		ObjectKey: objKey,
		Timestamp: timestamppb.New(ts),
	}
}

// Validate checks that the retire op names a Device key and valid timestamp.
func (o *RetireDeviceOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp marks the target Device as revoked, clears its capabilities,
// and retains the World object so terminal and Evidence history keep resolving.
func (o *RetireDeviceOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	// Validate the retire op and confirm the target is a Device object.
	if err := o.Validate(); err != nil {
		return false, err
	}
	if err := world_types.CheckObjectType(ctx, ws, o.GetObjectKey(), DeviceTypeID); err != nil {
		return false, err
	}

	// Read the current Device record before recording revocation.
	device, err := world.LookupObjectBody[Device](ctx, ws, o.GetObjectKey())
	if err != nil {
		return false, err
	}

	// Mark the Device revoked, preserve its history, and clear capabilities.
	ts := o.GetTimestamp()
	updated := device.CloneVT()
	updated.SetupState = DeviceSetupState_DEVICE_SETUP_STATE_REVOKED
	if updated.RevokedAt == nil {
		updated.RevokedAt = ts.CloneVT()
	}
	updated.Capabilities = nil
	updated.LastStatus = &DeviceStatus{
		Liveness:   DeviceLiveness_DEVICE_LIVENESS_OFFLINE,
		Message:    "device retired",
		ObservedAt: ts.CloneVT(),
	}
	updated.UpdatedAt = ts.CloneVT()

	// Persist the revoked Device record back into the World.
	_, _, err = world.AccessWorldObject(ctx, ws, o.GetObjectKey(), true, func(bcs *block.Cursor) error {
		bcs.SetBlock(updated, true)
		return nil
	})
	return false, err
}

// _ is a type assertion
var _ world.Operation = (*RetireDeviceOp)(nil)
