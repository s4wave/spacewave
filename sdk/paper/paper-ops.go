package s4wave_paper

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/sirupsen/logrus"
)

// Validate requires the Printer's fields and its first Connection.
func (o *CreatePrinterOp) Validate() error {
	if err := validateName(o.GetName()); err != nil {
		return err
	}
	return o.connect().Validate()
}

// ApplyWorldOp adds the Printer and connects the Device that found it.
func (o *CreatePrinterOp) ApplyWorldOp(ctx context.Context, le *logrus.Entry, ws world.WorldState, sender peer.ID) (bool, error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	err := addMachine(ctx, ws, o.GetObjectKey(), PrinterTypeID, o.GetUuid(), ReadPrinterUUID, &Printer{
		Name: o.GetName(), Uuid: o.GetUuid(), CreatedAt: o.GetTimestamp(),
	})
	if err != nil {
		return false, err
	}
	return o.connect().ApplyWorldOp(ctx, le, ws, sender)
}

// connect returns the operation that records the first Connection.
func (o *CreatePrinterOp) connect() *ConnectOp {
	return &ConnectOp{
		DeviceObjectKey: o.GetDeviceObjectKey(), MachineObjectKey: o.GetObjectKey(),
		EquipmentId: o.GetEquipmentId(), Timestamp: o.GetTimestamp(),
	}
}

// Validate requires the Scanner's fields and its first Connection.
func (o *CreateScannerOp) Validate() error {
	if err := validateName(o.GetName()); err != nil {
		return err
	}
	return o.connect().Validate()
}

// ApplyWorldOp adds the Scanner and connects the Device that found it.
func (o *CreateScannerOp) ApplyWorldOp(ctx context.Context, le *logrus.Entry, ws world.WorldState, sender peer.ID) (bool, error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	err := addMachine(ctx, ws, o.GetObjectKey(), ScannerTypeID, o.GetUuid(), ReadScannerUUID, &Scanner{
		Name: o.GetName(), Uuid: o.GetUuid(), CreatedAt: o.GetTimestamp(),
	})
	if err != nil {
		return false, err
	}
	return o.connect().ApplyWorldOp(ctx, le, ws, sender)
}

// connect returns the operation that records the first Connection.
func (o *CreateScannerOp) connect() *ConnectOp {
	return &ConnectOp{
		DeviceObjectKey: o.GetDeviceObjectKey(), MachineObjectKey: o.GetObjectKey(),
		EquipmentId: o.GetEquipmentId(), Timestamp: o.GetTimestamp(),
	}
}

// Validate requires both ends, the equipment ID and the timestamp.
func (o *ConnectOp) Validate() error {
	if err := o.connection().Validate(); err != nil {
		return err
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp records the Connection between the Device and the machine, or
// updates the one they have.
func (o *ConnectOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	// Require a Device and a machine at the two ends.
	if err := o.Validate(); err != nil {
		return false, err
	}
	if err := world_types.CheckObjectType(ctx, ws, o.GetDeviceObjectKey(), s4wave_device.DeviceTypeID); err != nil {
		return false, errors.Wrap(err, "connection Device")
	}
	typeID, err := world_types.GetObjectType(ctx, ws, o.GetMachineObjectKey())
	if err != nil {
		return false, err
	}
	if typeID != PrinterTypeID && typeID != ScannerTypeID {
		return false, errors.Errorf("%q is not a printer or scanner", o.GetMachineObjectKey())
	}

	// Create the Connection, or update the one this pair had.
	key := connectionKey(o.GetDeviceObjectKey(), o.GetMachineObjectKey())
	connection := o.connection()
	existing, err := world.LookupObjectBody[Connection](ctx, ws, key)
	switch {
	case errors.Is(err, world.ErrObjectNotFound):
		err = createObject(ctx, ws, key, ConnectionTypeID, connection)
	case err == nil && existing.GetEquipmentId() != connection.GetEquipmentId():
		connection.CreatedAt = existing.GetCreatedAt()
		_, _, err = world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(connection, true)
			return nil
		})
	}
	if err != nil {
		return false, err
	}

	// Write its edges again, since deleting either end removed them.
	return false, world.SetRefQuads(ctx, ws, key, connection)
}

// connection returns the block a new Connection starts with.
func (o *ConnectOp) connection() *Connection {
	return &Connection{
		DeviceObjectKey: o.GetDeviceObjectKey(), MachineObjectKey: o.GetMachineObjectKey(),
		EquipmentId: o.GetEquipmentId(), CreatedAt: o.GetTimestamp(),
	}
}

// connectionKey returns the key of the one Connection between a Device and a
// machine.
func connectionKey(deviceKey, machineKey string) string {
	return machineKey + "/connection/" + deviceKey
}

// addMachine creates a Printer or Scanner. It keeps the object that already
// has the key when that is the same machine, so two people who add one machine
// at MachineKey share it.
func addMachine(
	ctx context.Context,
	ws world.WorldState,
	objectKey, typeID, uuid string,
	readUUID func(ctx context.Context, ws world.WorldState, key string) (string, error),
	body block.Block,
) error {
	// Compare the machine at the key, if there is one.
	if have, err := world_types.GetObjectType(ctx, ws, objectKey); err != nil {
		return err
	} else if have == typeID && uuid != "" {
		same, err := readUUID(ctx, ws, objectKey)
		if err != nil || same == uuid {
			return err
		}
	}
	return createObject(ctx, ws, objectKey, typeID, body)
}

// createObject stores body at a new object key with its type.
func createObject(ctx context.Context, ws world.WorldState, objectKey, typeID string, body block.Block) error {
	// Create the object with its block.
	created, _, err := world.CreateWorldObject(ctx, ws, objectKey, func(bcs *block.Cursor) error {
		bcs.SetBlock(body, true)
		return nil
	})
	world.ReleaseObjectState(created)
	if err != nil {
		return err
	}
	return world_types.SetObjectType(ctx, ws, objectKey, typeID)
}

// _ is a type assertion.
var (
	_ world.Operation = (*CreatePrinterOp)(nil)
	_ world.Operation = (*CreateScannerOp)(nil)
	_ world.Operation = (*ConnectOp)(nil)
)
