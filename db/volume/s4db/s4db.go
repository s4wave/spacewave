//go:build !js && !wasip1

// Package volume_s4db implements the Volume on one s4db database file.
//
// Blocks, metadata, and the garbage collection graph share the file's key
// space. The database commits each write transaction atomically and durably,
// so a publication writes its blocks and references in one commit.
package volume_s4db

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/db/coord"
	coord_inmem "github.com/s4wave/spacewave/db/coord/inmem"
	coord_s4db "github.com/s4wave/spacewave/db/coord/s4db"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_vlogger "github.com/s4wave/spacewave/db/kvtx/vlogger"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	"github.com/s4wave/spacewave/db/util/diskfree"
	"github.com/s4wave/spacewave/db/volume"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

// partialPagesEnv names the environment variable that, set to "1", opens
// the database with s4db.Options.WritePartialPages, the writes before edge
// pages.
const partialPagesEnv = "SPACEWAVE_S4DB_PARTIAL_PAGES"

// moveLongValuesEnv names the environment variable that, set to "0", opens the
// database without s4db.Options.MoveLongValues, so the cleaner leaves values
// longer than a chunk where they are.
const moveLongValuesEnv = "SPACEWAVE_S4DB_MOVE_LONG_VALUES"

// foldLevel0Env names the environment variable that, set to "0", opens the
// database without s4db.Options.FoldLevel0, so every merge of level 0 rewrites
// the level 1 runs it overlaps.
const foldLevel0Env = "SPACEWAVE_S4DB_FOLD_LEVEL0"

// retireStrayLogEnv names the environment variable that, set to "0", opens a
// database without s4db.Options.RetireStrayLog, so log chunks that an earlier
// version left behind keep their space.
const retireStrayLogEnv = "SPACEWAVE_S4DB_RETIRE_STRAY_LOG"

// ControllerID identifies the s4db volume controller.
const ControllerID = "hydra/volume/s4db"

// Version is the version of the s4db volume implementation.
var Version = controller.MustParseVersion("0.0.1")

// ErrMigrateShared is returned when a Volume file needs a format migration
// while another process has it open.
var ErrMigrateShared = errors.New("volume format migration waits for other processes to close the file")

// ErrConvertUnsupported is returned on Windows when a Volume file needs a
// format conversion. Windows cannot sync a directory, so the conversion
// cannot prove its backup link and its rename durable before the new file
// takes writes. Copy the stopped volume with spacewave debug volume-copy
// instead.
var ErrConvertUnsupported = errors.New("automatic volume format conversion is not supported on Windows")

// ErrConvertLinked is returned when a bolt Volume file has another hard link.
// Replacing one name would leave the other naming the bolt file, where a
// writer's commits would miss the converted Volume. Remove the other link,
// or copy the stopped volume with spacewave debug volume-copy.
var ErrConvertLinked = errors.New("bolt volume file has another hard link")

// Volume is the s4db volume.
type Volume = volume_kvtx.Volume

// NewVolume opens the database file named by conf, creating it when absent
// and converting a bolt Volume file in place. With ReadOnly set it opens an
// existing file read-only, writes nothing, and refuses a file that needs a
// conversion or a format upgrade with volume.ErrReadOnlyUpgrade.
func NewVolume(ctx context.Context, le *logrus.Entry, conf *Config) (_ *Volume, err error) {
	// Check the config.
	if err := conf.Validate(); err != nil {
		return nil, volume.Permanent(err)
	}
	keys, err := store_kvkey.NewKVKey(conf.GetKvKeyOpts())
	if err != nil {
		return nil, err
	}

	// Convert a bolt Volume file, which a read-only open refuses.
	path, readOnly := conf.GetPath(), conf.GetReadOnly()
	if readOnly {
		isBolt, err := isBoltFile(path)
		if err != nil {
			return nil, err
		}
		if isBolt {
			return nil, volume.Permanent(volume.ErrReadOnlyUpgrade)
		}
	}
	if !readOnly {
		if err := convertBolt(ctx, le, path); err != nil {
			return nil, err
		}
	}

	// Open the database, counting the values of each of the Volume's key
	// families.
	families := volume_kvtx.ValueFamilies(keys)
	prefixes := make([][]byte, len(families))
	for i, f := range families {
		prefixes[i] = f.Prefix
	}
	opts := s4db.Options{
		CacheBytes: int(conf.GetCacheBytes()),
		Families:   prefixes,
		ReadOnly:   readOnly,

		WritePartialPages: os.Getenv(partialPagesEnv) == "1",
		MoveLongValues:    os.Getenv(moveLongValuesEnv) != "0",
		FoldLevel0:        os.Getenv(foldLevel0Env) != "0",
		RetireStrayLog:    os.Getenv(retireStrayLogEnv) != "0",
	}

	// Open it, converting a file the previous engine wrote in place first,
	// and hold it until the Volume owns it, so a failed open releases the
	// file's claim for the next open.
	db, err := Open(ctx, le, path, opts)
	if err != nil {
		return nil, err
	}
	var op volume.Opening
	defer op.Settle(&err)
	op.Hold(db.Close)
	var store kvtx.Store = db
	if conf.GetVerbose() {
		store = kvtx_vlogger.NewVLogger(le, store)
	}

	// A migration rewrites keys that another process may still read in the
	// old layout, so it waits until this process holds the file alone. A
	// read-only open makes none, and the Volume refuses a stale store.
	stale, err := volume_kvtx.NeedsFormatUpgrade(ctx, db, keys)
	if err == nil && !stale && !readOnly && conf.GetStoreConfig().GetStampHeldFormat() {
		stale, err = volume_kvtx.NeedsHeldStamp(ctx, db, keys)
	}
	if err == nil && stale && !readOnly {
		var shared bool
		shared, err = db.Shared()
		if err == nil && shared {
			err = ErrMigrateShared
		}
	}
	if err != nil {
		return nil, err
	}

	// Build the Volume, which owns the database from here, including when
	// its build fails.
	stats := func(ctx context.Context) (*volume.StorageStats, error) {
		return storageStats(ctx, db, path)
	}
	op.Handoff()
	vol, err := volume_kvtx.NewVolumeWithBackend(
		func(id string, _ coord.Coordinator) coord.Coordinator {
			return coord_s4db.NewCoordinator(db, coord_inmem.ForVolume(id))
		},
		le,
		func(f *volume.VolumeFlows) {
			st, err := db.Stats(context.Background())
			if err != nil {
				return
			}
			f.Values = valueFlows(families, st.Families)
			f.BackgroundWaitMax = st.BackgroundWaitMax
		},
		ctx, ControllerID, keys, store, conf.GetStoreConfig(),
		conf.GetNoGenerateKey() || conf.GetVolumeConfig().GetNoGenerateKey(), conf.GetNoWriteKey(), stats, db.Close,
		func() error {
			ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
			defer cancel()
			return Remove(ctx, path)
		},
	)
	if err != nil {
		return nil, err
	}
	if from, upgraded := vol.FormatUpgrade(); upgraded {
		le.WithFields(logrus.Fields{
			"volume-id": vol.GetID(),
			"path":      path,
			"from":      from,
			"to":        store_kvkey.FormatVersion,
		}).Info("volume format upgraded")
	}
	if !readOnly && conf.GetStoreConfig().GetCollectorFrees() {
		le.WithField("path", path).Info("volume collector frees on")
	}

	// Measure the backing file and disk for the volume health report.
	vol.SetHealthSizes(func(ctx context.Context) (volume_kvtx.HealthSizes, error) {
		return healthSizes(ctx, db, path, conf.GetReserveBytes())
	})
	return vol, nil
}

// valueFlows labels the flows of the database opened with families. The last
// flow counts the keys under none of the family prefixes.
func valueFlows(families []volume_kvtx.ValueFamily, flows []s4db.Flow) []volume.ValueFlow {
	out := make([]volume.ValueFlow, len(flows))
	for i, f := range flows {
		name := "other"
		if i < len(families) {
			name = families[i].Name
		}
		out[i] = volume.ValueFlow{Family: name, Written: uint64(f.Written), Freed: uint64(f.Freed)} // #nosec G115 -- a flow is not negative.
	}
	return out
}

// GetDB returns the database of an s4db Volume, or nil for another Volume.
func GetDB(vol volume.Volume) *s4db.DB {
	// Unwrap the verbose logger from the Volume's store.
	kv, ok := vol.(volume_kvtx.KvtxVolume)
	if !ok {
		return nil
	}
	store := kv.GetKvtxStore()
	if l, ok := store.(*kvtx_vlogger.VLoggerStore); ok {
		store = l.Unwrap()
	}
	db, _ := store.(*s4db.DB)
	return db
}

// storageStats reports the size of the file at path and the number of keys
// in db.
func storageStats(ctx context.Context, db *s4db.DB, path string) (*volume.StorageStats, error) {
	// Measure the file.
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}

	// Count the keys in a snapshot.
	tx, err := db.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	count, err := tx.Size(ctx)
	if err != nil {
		return nil, err
	}
	return &volume.StorageStats{TotalBytes: uint64(fi.Size()), BlockCount: count}, nil //nolint:gosec
}

// healthSizes measures the file's length and live values through db and the
// space free on its disk, and chooses the disk reserve: reserveBytes when
// positive, none when negative, and otherwise the disk one collection needs
// before collection frees any disk space.
func healthSizes(ctx context.Context, db *s4db.DB, path string, reserveBytes int64) (volume_kvtx.HealthSizes, error) {
	// Read the file's sizes as of the published state.
	st, err := db.Stats(ctx)
	if err != nil {
		return volume_kvtx.HealthSizes{}, err
	}

	// Measure the free disk.
	freeBytes, err := diskfree.Bytes(filepath.Dir(path))
	if err != nil {
		return volume_kvtx.HealthSizes{}, err
	}

	// Choose the reserve.
	if reserveBytes == 0 {
		reserveBytes = st.CollectBytes
	}
	return volume_kvtx.HealthSizes{
		FileBytes:      uint64(st.FileBytes), //nolint:gosec
		LiveValueBytes: uint64(st.LiveBytes), //nolint:gosec
		FreeDiskBytes:  freeBytes,
		ReserveBytes:   uint64(max(reserveBytes, 0)), //nolint:gosec
	}, nil
}
