//go:build !js && bldr_sqlite

package storage_native

import (
	"context"
	"os"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/s4wave/spacewave/bldr/storage"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_sqlite "github.com/s4wave/spacewave/db/volume/sqlite"
)

const SqliteDBExt = ".db"

// SqliteDB implements the SqliteDB database.
type SqliteDB struct {
	verbose bool
	rootDir string
}

// NewSqliteDB constructs an SqliteDB storage handle.
func NewSqliteDB(verbose bool, rootDir string) storage.Storage {
	return &SqliteDB{verbose: verbose, rootDir: rootDir}
}

// GetStorageInfo returns StorageInfo.
func (i *SqliteDB) GetStorageInfo() *storage.StorageInfo {
	return &storage.StorageInfo{}
}

// AddFactories adds the factories to the resolver.
func (i *SqliteDB) AddFactories(b bus.Bus, sr *static.Resolver) {
	sr.AddFactory(volume_sqlite.NewFactory(b))
}

// BuildVolumeConfig creates the volume config for the store ID.
// Returns nil if the storage cannot produce Volume.
func (i *SqliteDB) BuildVolumeConfig(id string, baseVolCtrlConf *volume_controller.Config) (config.Config, error) {
	path, err := volumeFile(i.rootDir, id, SqliteDBExt)
	if err != nil {
		return nil, err
	}
	return &volume_sqlite.Config{
		Path:         path,
		Table:        "bldr",
		Verbose:      i.verbose,
		VolumeConfig: baseVolCtrlConf,
	}, nil
}

// DeleteVolume removes the SQLite database file for the given volume ID.
func (i *SqliteDB) DeleteVolume(ctx context.Context, id string) error {
	path, err := volumeFile(i.rootDir, id, SqliteDBExt)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

func init() {
	storageMethods = append(storageMethods, func(b bus.Bus, rootDir string) []storage.Storage {
		return []storage.Storage{NewSqliteDB(false, rootDir)}
	})
}

// _ is a type assertion
var _ storage.Storage = (*SqliteDB)(nil)
