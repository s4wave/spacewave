package s4wave_paper

import (
	"context"

	"github.com/aperturerobotics/cayley/quad"
	"github.com/s4wave/spacewave/db/world"
)

// ConnectionEntry is a Connection with its object key.
type ConnectionEntry struct {
	// Key is the object key.
	Key string
	// Connection is the block state.
	Connection *Connection
}

// ListConnections walks from a Printer or Scanner to every Connection that
// reaches it. It leaves out those of a deleted Device.
func ListConnections(ctx context.Context, ws world.WorldState, machineKey string) ([]ConnectionEntry, error) {
	// Find the Connections by their indexed edge to the machine.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", quad.IRI(Connection_MachineObjectKeyPredicate).String(), machineKey, ""), 0)
	if err != nil {
		return nil, err
	}

	// Read each one, and keep it while its Device exists.
	out := make([]ConnectionEntry, 0, len(quads))
	for _, q := range quads {
		key, err := world.GraphValueToKey(q.GetSubject())
		if err != nil {
			return nil, err
		}
		connection, err := world.LookupObjectBody[Connection](ctx, ws, key)
		if err != nil {
			return nil, err
		}

		// Deleting a Device removes the edge to it. Reading the edge instead of
		// the Device keeps a watch from waking on each status it reports.
		device, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(
			key, quad.IRI(Connection_DeviceObjectKeyPredicate).String(), connection.GetDeviceObjectKey(), "",
		), 1)
		if err != nil {
			return nil, err
		}
		if len(device) == 0 {
			continue
		}
		out = append(out, ConnectionEntry{Key: key, Connection: connection})
	}
	return out, nil
}

// LookupConnection returns the key of the Connection between a Device and a
// machine, or "" when there is none.
func LookupConnection(ctx context.Context, ws world.WorldState, deviceKey, machineKey string) (string, error) {
	connections, err := ListConnections(ctx, ws, machineKey)
	if err != nil {
		return "", err
	}
	for _, entry := range connections {
		if entry.Connection.GetDeviceObjectKey() == deviceKey {
			return entry.Key, nil
		}
	}
	return "", nil
}
