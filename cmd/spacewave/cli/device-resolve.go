//go:build !js

package spacewave_cli

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// deviceEntry pairs a Device's World object key with its decoded state.
type deviceEntry struct {
	key    string
	device *s4wave_device.Device
}

// listDevicesInWorld returns every spacewave/device object in engine.
func listDevicesInWorld(ctx context.Context, engine *sdk_engine.SDKEngine) ([]deviceEntry, error) {
	// List all object keys under devices/ in the World.
	wc, err := listWorldContents(ctx, engine, "devices/")
	if err != nil {
		return nil, err
	}

	// Read each Device body inside a single read-only World transaction.
	var entries []deviceEntry
	err = world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		// Start over on a replay.
		entries = nil
		for _, obj := range wc.GetObjects() {
			if obj.GetObjectType() != s4wave_device.DeviceTypeID {
				continue
			}
			dev, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, obj.GetObjectKey())
			if err != nil {
				continue
			}
			entries = append(entries, deviceEntry{key: obj.GetObjectKey(), device: dev})
		}
		return nil
	})
	return entries, err
}

// resolveDeviceInWorld resolves query by exact key, devices/<query>, Device
// label, or unique key/ID prefix.
func resolveDeviceInWorld(ctx context.Context, engine *sdk_engine.SDKEngine, query string) (string, *s4wave_device.Device, error) {
	// Reject empty queries before scanning the World.
	q := strings.TrimSpace(query)
	if q == "" {
		return "", nil, errors.New("device name or key is required")
	}

	// Fast path: check exact key or devices/<query> directly.
	var directKey string
	var directDev *s4wave_device.Device
	_ = world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		for _, candidate := range []string{q, "devices/" + q} {
			if err := world_types.CheckObjectType(ctx, ws, candidate, s4wave_device.DeviceTypeID); err != nil {
				continue
			}
			dev, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, candidate)
			if err == nil {
				directKey, directDev = candidate, dev
				return nil
			}
		}
		return nil
	})
	if directDev != nil {
		return directKey, directDev, nil
	}

	// Collect label matches and ID prefix matches across all Devices in the Space.
	entries, err := listDevicesInWorld(ctx, engine)
	if err != nil {
		return "", nil, err
	}
	var labelMatches, prefixMatches []deviceEntry
	lowerQ := strings.ToLower(q)
	for _, e := range entries {
		if e.device.GetLabel() == q || strings.ToLower(e.device.GetLabel()) == lowerQ {
			labelMatches = append(labelMatches, e)
			continue
		}
		id := strings.TrimPrefix(e.key, "devices/")
		if strings.HasPrefix(id, q) || strings.HasPrefix(e.key, q) {
			prefixMatches = append(prefixMatches, e)
		}
	}

	// Prefer a unique label match, then a unique prefix match.
	if len(labelMatches) == 1 {
		return labelMatches[0].key, labelMatches[0].device, nil
	}
	if len(labelMatches) > 1 {
		return "", nil, errors.Errorf("ambiguous device label %q (%d matches); use full devices/<id> key", q, len(labelMatches))
	}
	if len(prefixMatches) == 1 {
		return prefixMatches[0].key, prefixMatches[0].device, nil
	}
	if len(prefixMatches) > 1 {
		return "", nil, errors.Errorf("ambiguous device prefix %q (%d matches)", q, len(prefixMatches))
	}
	return "", nil, errors.Errorf("device %q not found", q)
}
