package plugin_host_storage

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host_storage_volume "github.com/s4wave/spacewave/bldr/plugin/host/storage/volume"
	"github.com/s4wave/spacewave/bldr/storage"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_rpc_client "github.com/s4wave/spacewave/db/volume/rpc/client"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
)

// PluginHostStorage provides storage via the plugin host.
type PluginHostStorage struct {
	// b is the plugin bus, which reaches the host.
	b bus.Bus
	// storageID selects the host provider. Empty selects its default provider.
	storageID string
}

// NewPluginHostStorage constructs the storage.
func NewPluginHostStorage(b bus.Bus, storageID string) *PluginHostStorage {
	return &PluginHostStorage{b: b, storageID: storageID}
}

// GetStorageInfo returns StorageInfo.
func (s *PluginHostStorage) GetStorageInfo() *storage.StorageInfo {
	return &storage.StorageInfo{}
}

// AddFactories adds the factories to the resolver.
func (s *PluginHostStorage) AddFactories(b bus.Bus, sr *static.Resolver) {
	sr.AddFactory(volume_rpc_client.NewFactory(b))
	sr.AddFactory(plugin_host_storage_volume.NewFactory(b))
}

// BuildVolumeConfig creates the volume config for the store ID.
// Returns nil if the storage cannot produce Volume.
// baseVolCtrlConf can be nil.
func (s *PluginHostStorage) BuildVolumeConfig(id string, baseVolCtrlConf *volume_controller.Config) (config.Config, error) {
	return &plugin_host_storage_volume.Config{
		StorageId:       s.storageID,
		StorageVolumeId: id,
		VolumeConfig:    baseVolCtrlConf,
	}, nil
}

// DeleteVolume asks the plugin host to delete the volume, since only the host
// owns its file. The host waits until this plugin's use of the volume ended.
func (s *PluginHostStorage) DeleteVolume(ctx context.Context, id string) error {
	// Look up the plugin host client.
	serviceID := bldr_plugin.HostServiceIDPrefix + bldr_plugin.SRPCPluginHostServiceID
	clients, _, ref, err := bifrost_rpc.ExLookupRpcClient(ctx, s.b, serviceID, "bldr/plugin/host/storage", true, nil)
	if err != nil {
		return err
	}
	defer ref.Release()

	// Delete the volume in the host storage that BuildVolumeConfig opens it in.
	host := bldr_plugin.NewSRPCPluginHostClientWithServiceID(clients[0], serviceID)
	_, err = host.DeleteStorageVolume(ctx, &bldr_plugin.DeleteStorageVolumeRequest{
		StorageId:       s.storageID,
		StorageVolumeId: id,
	})
	return err
}

// _ is a type assertion
var _ storage.Storage = (*PluginHostStorage)(nil)
