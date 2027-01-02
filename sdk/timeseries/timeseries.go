// Package s4wave_timeseries is the contract of the timeseries ObjectType: a
// World object holding labelled sample series, written by one Device, such
// as the history a pose recorder keeps.
package s4wave_timeseries

import (
	"context"
	"math"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	block_kvtx "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// TypeID is the ObjectType of a timeseries object.
const TypeID = "timeseries"

// Key prefixes of the object's key-value tree that the contract defines. The
// core timeseries store owns the other prefixes: 0x01 for series pages and
// 0x02 for segments.
const (
	// MetaKeyPrefix is the key of the object's TimeSeriesMeta.
	MetaKeyPrefix byte = 0x00
	// StatusKeyPrefix is the key of the object's TimeSeriesStatus.
	StatusKeyPrefix byte = 0x03
)

// DefaultRetention is the retention of an object that sets none.
const DefaultRetention = 15 * 24 * time.Hour

// MetaKey returns the key of the object's TimeSeriesMeta.
func MetaKey() []byte {
	return []byte{MetaKeyPrefix}
}

// StatusKey returns the key of the object's TimeSeriesStatus.
func StatusKey() []byte {
	return []byte{StatusKeyPrefix}
}

// Retention returns how long the object keeps samples, at most the longest
// Duration.
func (m *TimeSeriesMeta) Retention() time.Duration {
	if ms := m.GetRetentionMs(); ms != 0 {
		return time.Duration(min(ms, uint64(math.MaxInt64/time.Millisecond))) * time.Millisecond
	}
	return DefaultRetention
}

// Create creates the World object key as an empty timeseries holding meta.
func Create(ctx context.Context, ws world.WorldState, key string, meta *TimeSeriesMeta) error {
	// Encode the meta.
	metaData, err := meta.MarshalVT()
	if err != nil {
		return err
	}

	// Create the object with an empty tree holding the meta.
	obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
		// Start an empty tree and write the meta into it.
		bcs.SetBlock(block_kvtx.NewKeyValueStore(0), true)
		kv, err := block_kvtx.BuildKvTransaction(ctx, bcs, true)
		if err != nil {
			return err
		}
		defer kv.Discard()
		if err := kv.Set(ctx, MetaKey(), metaData); err != nil {
			return err
		}
		return kv.Commit(ctx)
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		return errors.Wrapf(err, "create timeseries %q", key)
	}
	return world_types.SetObjectType(ctx, ws, key, TypeID)
}

// Access opens the tree of the timeseries key read only, calls fn with it,
// and releases it when fn returns. It returns world.ErrObjectNotFound when
// the object does not exist.
func Access(ctx context.Context, ws world.WorldState, key string, fn func(kv kvtx.Tx) error) error {
	// Open the object's tree read only for the length of fn.
	obj, err := world.MustGetObject(ctx, ws, key)
	if err != nil {
		return err
	}
	defer world.ReleaseObjectState(obj)
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		kv, err := block_kvtx.BuildKvTransaction(ctx, bcs, false)
		if err != nil {
			return err
		}
		defer kv.Discard()
		return fn(kv)
	})
	return err
}

// ReadMeta reads the object's meta from its tree.
func ReadMeta(ctx context.Context, kv kvtx.Tx) (*TimeSeriesMeta, error) {
	// Decode the meta, which every object holds.
	data, found, err := kv.Get(ctx, MetaKey())
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("missing timeseries meta")
	}
	meta := &TimeSeriesMeta{}
	return meta, errors.Wrap(meta.UnmarshalVT(data), "decode timeseries meta")
}

// ReadStatus reads the object's latest status from its tree. It returns nil
// until the writer has committed.
func ReadStatus(ctx context.Context, kv kvtx.Tx) (*TimeSeriesStatus, error) {
	data, found, err := kv.Get(ctx, StatusKey())
	if err != nil || !found {
		return nil, err
	}
	status := &TimeSeriesStatus{}
	return status, errors.Wrap(status.UnmarshalVT(data), "decode timeseries status")
}
