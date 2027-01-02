package storage_inmem

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/aperturerobotics/util/csync"
	"github.com/s4wave/spacewave/bldr/storage"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
)

// InmemStorage provides process-local storage. Each volume keeps its data
// until the volume is deleted or the storage is released, so a restarted
// volume controller reopens the same data as it would from disk.
type InmemStorage struct {
	// storageID identifies the storage in LookupStorage.
	storageID string
	// mtx guards volumes.
	mtx sync.Mutex
	// volumes holds the store behind each volume id.
	volumes map[string]*inmemVolume
	// storeConf configures each volume's store, such as its collector, or is
	// nil for the default store config.
	storeConf *store_kvtx.Config
}

// inmemVolume is the store behind one volume id.
type inmemVolume struct {
	// store holds the volume data.
	store store_kvtx.Store
	// lease admits one open volume at a time, as a file lock does for
	// on-disk storage.
	lease csync.Mutex
	// refs counts callers waiting on or holding lease (guarded by s.mtx).
	refs int
	// opened records whether lease was ever granted while live in s.volumes
	// (guarded by s.mtx).
	opened bool
}

// NewInmemStorage constructs in-memory storage registered as storageID.
func NewInmemStorage(storageID string) *InmemStorage {
	return &InmemStorage{
		storageID: storageID,
		volumes:   make(map[string]*inmemVolume),
	}
}

// NewInmemStorageWithStoreConfig constructs in-memory storage registered as
// storageID whose volumes open their stores with conf, such as a collector
// that frees.
func NewInmemStorageWithStoreConfig(storageID string, conf *store_kvtx.Config) *InmemStorage {
	s := NewInmemStorage(storageID)
	s.storeConf = conf
	return s
}

// GetStorageInfo returns StorageInfo.
func (s *InmemStorage) GetStorageInfo() *storage.StorageInfo {
	return &storage.StorageInfo{}
}

// AddFactories adds the factories to the resolver.
func (s *InmemStorage) AddFactories(b bus.Bus, sr *static.Resolver) {
	sr.AddFactory(NewVolumeFactory(b))
}

// BuildVolumeConfig creates the volume config for the volume id.
// baseVolCtrlConf can be nil.
func (s *InmemStorage) BuildVolumeConfig(id string, baseVolCtrlConf *volume_controller.Config) (config.Config, error) {
	return &VolumeConfig{
		StorageId:       s.storageID,
		StorageVolumeId: id,
		VolumeConfig:    baseVolCtrlConf,
	}, nil
}

// DeleteVolume drops the data for the volume id.
// The volume must be closed before calling this.
func (s *InmemStorage) DeleteVolume(ctx context.Context, id string) error {
	s.mtx.Lock()
	delete(s.volumes, id)
	s.mtx.Unlock()
	return nil
}

// HasVolume reports whether the storage holds data for the volume id: an open
// creates it, and DeleteVolume drops it.
func (s *InmemStorage) HasVolume(id string) bool {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	_, ok := s.volumes[id]
	return ok
}

// openVolume leases the store for the volume id, creating it when absent and
// waiting while another volume holds it. The returned release ends the lease.
func (s *InmemStorage) openVolume(ctx context.Context, id string) (store_kvtx.Store, func(), error) {
	for {
		// Reject already-canceled callers before creating a volume entry.
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}

		// Find or create the volume entry under the store lock.
		s.mtx.Lock()
		vol := s.volumes[id]
		if vol == nil {
			vol = &inmemVolume{store: kvtx_inmem.NewStore()}
			s.volumes[id] = vol
		}
		vol.refs++
		s.mtx.Unlock()

		// Lease the volume so concurrent openers serialize on its store.
		release, err := vol.lease.Lock(ctx)
		if err != nil {
			s.mtx.Lock()
			vol.refs--
			if !vol.opened && vol.refs == 0 && s.volumes[id] == vol {
				delete(s.volumes, id)
			}
			s.mtx.Unlock()
			return nil, nil, err
		}

		// Re-verify the entry is still current in case DeleteVolume ran while
		// this caller waited on the lease.
		s.mtx.Lock()
		stillLive := s.volumes[id] == vol
		if stillLive {
			vol.opened = true
		} else {
			vol.refs--
		}
		s.mtx.Unlock()
		if !stillLive {
			release()
			continue
		}

		return vol.store, func() {
			s.mtx.Lock()
			vol.refs--
			s.mtx.Unlock()
			release()
		}, nil
	}
}

// _ is a type assertion
var _ storage.Storage = (*InmemStorage)(nil)
