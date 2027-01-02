//go:build !js

package spacewave_cli

import (
	"cmp"
	"context"
	"slices"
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

// chooseDevice returns the key of the only Device among entries, or asks the
// person at the terminal. The list starts with this computer, which isLocal
// reports by key, and then the Devices that are online.
func chooseDevice(entries []deviceEntry, isLocal func(key string) bool) (string, error) {
	// Put the likely choices first.
	if len(entries) == 0 {
		return "", errors.New("this computer is not a Device of the Space: add it with 'spacewave device policy space add --space SPACE'")
	}
	isOnline := func(e deviceEntry) bool {
		return e.device.GetLastStatus().GetLiveness() == s4wave_device.DeviceLiveness_DEVICE_LIVENESS_ONLINE
	}
	rank := func(e deviceEntry) int {
		switch {
		case isLocal(e.key):
			return 0
		case isOnline(e):
			return 1
		default:
			return 2
		}
	}
	sorted := slices.SortedStableFunc(slices.Values(entries), func(a, b deviceEntry) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)),
			cmp.Compare(strings.ToLower(deviceName(a.key, a.device)), strings.ToLower(deviceName(b.key, b.device))))
	})
	if len(sorted) == 1 {
		return sorted[0].key, nil
	}

	// Describe each one.
	items := make([]string, 0, len(sorted))
	for _, e := range sorted {
		item := deviceName(e.key, e.device)
		switch {
		case isLocal(e.key):
			item += " (this computer)"
		case !isOnline(e):
			item += " (offline)"
		}
		items = append(items, item)
	}
	index, err := chooseItem("Device", items)
	if err != nil {
		return "", err
	}
	return sorted[index].key, nil
}

// deviceName returns the label of a Device, or its key when it has none.
func deviceName(key string, device *s4wave_device.Device) string {
	return cmp.Or(device.GetLabel(), key)
}
