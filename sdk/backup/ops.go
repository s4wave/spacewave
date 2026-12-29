package s4wave_backup

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// Validate checks SaveMachineProfileOp fields before World application.
func (o *SaveMachineProfileOp) Validate() error {
	if o.GetObjectKey() == "" {
		return world.ErrEmptyObjectKey
	}
	return o.GetProfile().Validate()
}

// ApplyWorldOp creates or updates the MachineProfile World object.
func (o *SaveMachineProfileOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return false, WriteMachineProfile(ctx, ws, o.GetObjectKey(), o.GetProfile())
}

// Validate checks CreateBackupSnapshotOp fields before World application.
func (o *CreateBackupSnapshotOp) Validate() error {
	if o.GetObjectKey() == "" {
		return world.ErrEmptyObjectKey
	}
	return o.GetSnapshot().Validate()
}

// ApplyWorldOp creates the immutable BackupSnapshot World object.
func (o *CreateBackupSnapshotOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return false, CreateBackupSnapshot(ctx, ws, o.GetObjectKey(), o.GetSnapshot())
}

// _ is a type assertion
var (
	_ world.Operation = (*SaveMachineProfileOp)(nil)
	_ world.Operation = (*CreateBackupSnapshotOp)(nil)
)
