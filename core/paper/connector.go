//go:build !js

package core_paper

import (
	"context"
	"slices"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/routine"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/paper"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	"github.com/sirupsen/logrus"
)

// searchBackoff spaces searches that failed.
var searchBackoff = &backoff.Backoff{
	BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
	Exponential: &backoff.Exponential{InitialInterval: 1000, MaxInterval: 60000, Multiplier: 2},
}

// machine is a Printer or Scanner object the Device has no Connection to.
type machine struct {
	// key is the object key.
	key string
	// uuid is the UUID the machine reports.
	uuid string
}

// machines is the list a search looks for.
type machines struct {
	// all contains the machines in key order.
	all []machine
}

// connector records a Connection for each machine of one kind that the Device
// reaches. It searches the network only while the Space has a machine without
// one, so a Space whose machines are all connected costs nothing.
type connector[E paper.Equipment[S], S paper.Status[S]] struct {
	// le logs recorded Connections.
	le *logrus.Entry
	// engine is the World of the Space.
	engine world.Engine
	// deviceKey is the Device's own object.
	deviceKey string
	// typeID is the object type of the machines.
	typeID string
	// readUUID reads the UUID of the machine at a key.
	readUUID func(ctx context.Context, ws world.WorldState, key string) (string, error)
	// directory finds the equipment.
	directory paper.Directory[E]
}

// run follows the machines of the Space until ctx ends.
func (c *connector[E, S]) run(ctx context.Context) error {
	// Search again whenever the list of unconnected machines changes.
	search := routine.NewStateRoutineContainer(func(a, b *machines) bool {
		return a == b || (a != nil && b != nil && slices.Equal(a.all, b.all))
	}, routine.WithRetry(searchBackoff))
	search.SetStateRoutine(c.search)
	search.SetContext(ctx, true)
	defer search.ClearContext()

	// Read the list again after each commit that touches it.
	return world.WatchView(ctx, c.engine, func(ctx context.Context, ws world.WorldState) error {
		missing, err := c.readMissing(ctx, ws)
		if err != nil {
			return err
		}
		search.SetState(missing)
		return nil
	})
}

// readMissing lists the machines without a Connection to this Device, or nil
// when there are none.
func (c *connector[E, S]) readMissing(ctx context.Context, ws world.WorldState) (*machines, error) {
	var out machines
	err := world_types.IterateObjectsWithType(ctx, ws, c.typeID, func(key string) (bool, error) {
		// Only a UUID proves that two Devices see the same machine.
		uuid, err := c.readUUID(ctx, ws, key)
		if err != nil || uuid == "" {
			return err == nil, err
		}
		connected, err := s4wave_paper.LookupConnection(ctx, ws, c.deviceKey, key)
		if err == nil && connected == "" {
			out.all = append(out.all, machine{key: key, uuid: uuid})
		}
		return err == nil, err
	})
	if err != nil || len(out.all) == 0 {
		return nil, err
	}
	return &out, nil
}

// search browses the network and connects each missing machine it finds. The
// commit removes the machine from the list, which ends or restarts the search.
func (c *connector[E, S]) search(ctx context.Context, missing *machines) error {
	return c.directory.Watch(ctx, func(all []E) error {
		// Index the equipment, whose ID is its UUID when it has one.
		found := make(map[string]struct{}, len(all))
		for _, e := range all {
			found[e.ID()] = struct{}{}
		}

		// Record a Connection to each machine among it.
		for _, m := range missing.all {
			if _, ok := found[m.uuid]; !ok {
				continue
			}
			op := &s4wave_paper.ConnectOp{
				DeviceObjectKey: c.deviceKey, MachineObjectKey: m.key, EquipmentId: m.uuid, Timestamp: timestamppb.Now(),
			}
			err := world.ExecTransaction(ctx, c.engine, true, func(ctx context.Context, ws world.WorldState) error {
				_, err := op.ApplyWorldOp(ctx, c.le, ws, "")
				return err
			})
			if err != nil {
				return err
			}
			c.le.WithField("machine", m.key).Info("connected to a printer or scanner of the Space")
		}
		return nil
	})
}
