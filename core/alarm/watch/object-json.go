package core_alarm_watch

import (
	"bytes"
	"context"
	"unicode/utf8"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/world"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// maxObjectJSONBytes bounds JSON bodies projected into WatchInput.Objects.
const maxObjectJSONBytes = 256 << 10

// readObjectJSON projects a recognized World object body into canonical JSON so
// Alarm PureFunctions can inspect FlowgraphRun, FlowgraphGate, Device, or JSON
// Blob state without polling. Storage, decode, or size-bound errors return an
// error so Alarm.Error surfaces them instead of falsely clearing active Alarms.
func readObjectJSON(ctx context.Context, ws world.WorldState, key, typeID string) (string, error) {
	// Dispatch recognized Spacewave World object types first.
	switch typeID {
	case s4wave_flowgraph.FlowgraphRunTypeID:
		return readFlowgraphRunJSON(ctx, ws, key)
	case s4wave_flowgraph.FlowgraphGateTypeID:
		gate, err := s4wave_flowgraph.LookupFlowgraphGateBody(ctx, ws, key)
		if err != nil {
			return "", errors.Wrapf(err, "read flowgraph gate %q", key)
		}
		raw, err := gate.MarshalJSON()
		return marshalBoundedJSON(key, raw, err)
	case s4wave_device.DeviceTypeID:
		dev, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, key)
		if err != nil {
			return "", errors.Wrapf(err, "read device %q", key)
		}
		raw, err := dev.MarshalJSON()
		return marshalBoundedJSON(key, raw, err)
	case "", "blob":
		return readJSONBlob(ctx, ws, key)
	default:
		// Leave unrecognized typed protobuf objects empty rather than guessing Blob layout.
		return "", nil
	}
}

// readFlowgraphRunJSON marshals a FlowgraphRun into bounded JSON, projecting
// its summary fields (state, paused_branches, visits) when full activation and
// arrival history exceeds maxObjectJSONBytes.
func readFlowgraphRunJSON(ctx context.Context, ws world.WorldState, key string) (string, error) {
	// Read the full FlowgraphRun and return it directly when within the cap.
	run, _, err := s4wave_flowgraph.ReadFlowgraphRun(ctx, ws, key)
	if err != nil {
		return "", errors.Wrapf(err, "read flowgraph run %q", key)
	}
	raw, err := run.MarshalJSON()
	if err != nil {
		return "", errors.Wrapf(err, "marshal flowgraph run %q", key)
	}
	if len(raw) <= maxObjectJSONBytes {
		return string(raw), nil
	}

	// Project only the run status and paused-branch fields when full history is large.
	summary := &s4wave_flowgraph.FlowgraphRun{
		FlowgraphKey:   run.GetFlowgraphKey(),
		State:          run.GetState(),
		Standing:       run.GetStanding(),
		PausedNode:     run.GetPausedNode(),
		PauseReason:    run.GetPauseReason(),
		PausedBranches: run.GetPausedBranches(),
		Visits:         run.GetVisits(),
	}
	raw, err = summary.MarshalJSON()
	return marshalBoundedJSON(key, raw, err)
}

// readJSONBlob reads a valid raw or chunked Blob holding UTF-8 JSON object or
// array bytes up to maxObjectJSONBytes, ignoring non-Blob or non-JSON payloads.
func readJSONBlob(ctx context.Context, ws world.WorldState, key string) (string, error) {
	// Acquire the object handle before inspecting its Blob layout.
	obj, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		return "", err
	}

	// Read raw or chunked Blob bytes within maxObjectJSONBytes, ignoring non-Blob payloads.
	var raw []byte
	var isBlob bool
	var tooLarge bool
	_, _, err = world.AccessObjectState(ctx, obj, false, func(cursor *block.Cursor) error {
		// Reject non-Blob protobufs that carry unknown fields or fail Blob validation.
		b, uErr := blob.UnmarshalBlob(ctx, cursor)
		if uErr != nil || b == nil || !b.DefinedFieldsOnly() || b.Validate() != nil {
			return nil
		}
		isBlob = true
		if b.GetTotalSize() > maxObjectJSONBytes {
			tooLarge = true
			return nil
		}

		// Read inline data directly or fetch chunked bytes into a bounded buffer.
		if inline, ok := b.InlineData(); ok {
			raw = append([]byte(nil), inline...)
			return nil
		}
		var buf bytes.Buffer
		if fetchErr := blob.FetchToBuffer(ctx, cursor, &buf); fetchErr != nil {
			return fetchErr
		}
		raw = buf.Bytes()
		return nil
	})
	if err != nil {
		return "", errors.Wrapf(err, "read blob %q", key)
	}
	if !isBlob {
		return "", nil
	}
	if tooLarge || len(raw) > maxObjectJSONBytes {
		return "", errors.Errorf("watched object %q exceeds %d-byte JSON limit", key, maxObjectJSONBytes)
	}

	// Accept only valid UTF-8 JSON objects or arrays.
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return "", nil
	}
	if !utf8.Valid(trimmed) || fastjson.ValidateBytes(trimmed) != nil {
		return "", nil
	}
	return string(trimmed), nil
}

// marshalBoundedJSON returns raw as a string or an error when marshaling failed
// or the encoded JSON exceeds maxObjectJSONBytes.
func marshalBoundedJSON(key string, raw []byte, err error) (string, error) {
	if err != nil {
		return "", errors.Wrapf(err, "marshal watched object %q", key)
	}
	if len(raw) > maxObjectJSONBytes {
		return "", errors.Errorf("watched object %q JSON (%d bytes) exceeds %d-byte limit", key, len(raw), maxObjectJSONBytes)
	}
	return string(raw), nil
}
