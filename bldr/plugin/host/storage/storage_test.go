package plugin_host_storage

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	configset_controller "github.com/aperturerobotics/controllerbus/controller/configset/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/core"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	plugin_host_configset "github.com/s4wave/spacewave/bldr/plugin/host/configset"
	"github.com/s4wave/spacewave/bldr/storage"
	storage_controller "github.com/s4wave/spacewave/bldr/storage/controller"
	storage_inmem "github.com/s4wave/spacewave/bldr/storage/inmem"
	storage_native "github.com/s4wave/spacewave/bldr/storage/native"
	storage_volume "github.com/s4wave/spacewave/bldr/storage/volume"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/volume"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_rpc_server "github.com/s4wave/spacewave/db/volume/rpc/server"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// newTestHost starts a host bus that runs config sets and serves volumes.
func newTestHost(t *testing.T, ctx context.Context) (bus.Bus, *static.Resolver) {
	// Start the bus with the volume RPC and config set controllers.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	hostBus, hostResolver, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	hostResolver.AddFactory(volume_rpc_server.NewFactory(hostBus))
	configSet, err := configset_controller.NewController(le, hostBus)
	if err != nil {
		t.Fatal(err)
	}
	release, err := hostBus.AddController(ctx, configSet, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return hostBus, hostResolver
}

// newTestPlugin starts a plugin with its own bus on the ordinary host RPC
// transport. Its default storage is the storage storageID of the host.
func newTestPlugin(t *testing.T, ctx context.Context, hostBus bus.Bus, storageID string, hostExports ...string) (bus.Bus, *PluginHostStorage) {
	// Start the plugin bus with the configset factory.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	pluginBus, pluginResolver, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	pluginResolver.AddFactory(plugin_host_configset.NewFactory(pluginBus))

	// Register the selected storage as the default storage controller.
	selected := NewPluginHostStorage(pluginBus, storageID)
	selected.AddFactories(pluginBus, pluginResolver)
	info := controller.NewInfo("test/plugin-storage", controller.MustParseVersion("0.0.1"), "")
	storageCtrl := storage_controller.BuildStorageController("default", []storage.Storage{selected}, info)
	release, err := pluginBus.AddController(ctx, storageCtrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	// Bridge the plugin bus to the host through the plugin host RPC.
	mux := srpc.NewMux(bifrost_rpc.NewInvoker(hostBus, "", true))
	server := plugin_host.NewPluginHostServer(ctx, hostBus, le, plugin_host.PluginHostServerConfig{
		PluginID:                "test-plugin",
		InstanceKey:             storageID,
		RegistrationInstanceKey: storageID,
		HostStorageID:           storageID,
		HostExportPluginIDs:     hostExports,
	})
	if err := bldr_plugin.SRPCRegisterPluginHost(mux, server); err != nil {
		t.Fatal(err)
	}
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))
	rpcCtrl := bifrost_rpc.NewClientController(le, pluginBus, info, client, []string{bldr_plugin.HostServiceIDPrefix})
	release, err = pluginBus.AddController(ctx, rpcCtrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return pluginBus, selected
}

// testVolumeConfig configures the volume id of a plugin's default storage.
func testVolumeConfig(id string) *storage_volume.Config {
	return &storage_volume.Config{
		StorageId:       "default",
		StorageVolumeId: id,
		VolumeConfig:    &volume_controller.Config{GcIntervalDur: "0"},
	}
}

// TestSelectedHostStorage isolates identical volume names over the real plugin
// configset and Volume RPC path, including an unresolved provider selection.
func TestSelectedHostStorage(t *testing.T) {
	// Build the host with two distinct providers and a default provider.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	hostBus, hostResolver := newTestHost(t, ctx)

	// Register one in-memory storage controller per provider id.
	for _, id := range []string{"default", "left/app", "right/app"} {
		st := storage_inmem.NewInmemStorage(id)
		st.AddFactories(hostBus, hostResolver)
		info := controller.NewInfo(storage_inmem.ControllerID, storage_inmem.Version, "")
		release, err := hostBus.AddController(ctx, storage_controller.BuildStorageController(id, []storage.Storage{st}, info), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}

	// Mount one volume name through each plugin's selected provider.
	mount := func(storageID, storageVolumeID string, hostExports ...string) (volume.Controller, error) {
		t.Helper()
		pluginBus, _ := newTestPlugin(t, ctx, hostBus, storageID, hostExports...)
		vol, ref, err := storage_volume.ExecVolumeController(ctx, pluginBus, testVolumeConfig(storageVolumeID))
		if err != nil {
			return nil, err
		}
		t.Cleanup(ref.Release)
		return vol, nil
	}

	// Equal names in different selected providers have separate identities and data.
	volumes := make([]volume.Volume, 0, 3)
	for _, id := range []string{"", "left/app", "right/app"} {
		ctrl, err := mount(id, "same/account", "test-plugin")
		if err != nil {
			t.Fatal(err)
		}
		vol, err := ctrl.GetVolume(ctx)
		if err != nil {
			t.Fatal(err)
		}
		volumes = append(volumes, vol)
	}
	ref, _, err := volumes[1].PutBlock(ctx, []byte("left-only"), &block.PutOpts{Sync: true, RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, vol := range volumes {
		found, err := vol.GetBlockExists(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		if found != (i == 1) {
			t.Fatalf("provider %d block visibility = %v", i, found)
		}
		if i != 1 && vol.GetPeerID() == volumes[1].GetPeerID() {
			t.Fatalf("provider %d shares the selected provider identity", i)
		}
	}

	// An unknown explicit provider stays pending and observes cancellation.
	missing, err := mount("missing", "same/account", "test-plugin")
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if vol, err := missing.GetVolume(waitCtx); err == nil || vol != nil {
		t.Fatalf("missing provider returned volume %v, error %v", vol, err)
	}

	// A plugin the host did not start gets the typed refusal, not a volume.
	refused, err := mount("", "other/account", "spacewave-core")
	if err != nil {
		t.Fatal(err)
	}
	if vol, err := refused.GetVolume(ctx); !errors.Is(err, bldr_plugin.ErrNotHostPlugin) || vol != nil {
		t.Fatalf("plugin outside the host set: volume %v, error %v, want %v", vol, err, bldr_plugin.ErrNotHostPlugin)
	}
	t.Log("plugin outside the host set opening a host storage volume: refused")
}

// TestDeleteHostVolume deletes a plugin's volume, which is a file that only the
// host can remove. The delete waits until the plugin closed the volume, keeps
// the other volumes, and is refused to a plugin the host did not start.
func TestDeleteHostVolume(t *testing.T) {
	// Give the host native storage in a directory.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	hostBus, hostResolver := newTestHost(t, ctx)
	dir := t.TempDir()
	st := storage_native.BuildStorage(hostBus, dir)[0]
	st.AddFactories(hostBus, hostResolver)
	info := controller.NewInfo("test/native-storage", controller.MustParseVersion("0.0.1"), "")
	release, err := hostBus.AddController(ctx, storage_controller.BuildStorageController("default", []storage.Storage{st}, info), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	files := func() []string {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return names
	}

	// Open two volumes in a plugin and write to the first.
	pluginBus, selected := newTestPlugin(t, ctx, hostBus, "", "test-plugin")
	open := func(id string) (volume.Volume, func()) {
		ctrl, ref, err := storage_volume.ExecVolumeController(ctx, pluginBus, testVolumeConfig(id))
		if err != nil {
			t.Fatal(err)
		}
		vol, err := ctrl.GetVolume(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return vol, ref.Release
	}
	vol, closeVol := open("local/account")
	if _, _, err := vol.PutBlock(ctx, []byte("account data"), &block.PutOpts{Sync: true, RefsKnown: true}); err != nil {
		t.Fatal(err)
	}
	_, closeKept := open("local/kept")
	defer closeKept()
	if got := files(); len(got) != 2 {
		t.Fatalf("host files %v, want one per volume", got)
	}

	// The open volume cannot delete itself, and must say so.
	if err := vol.Delete(); !errors.Is(err, volume.ErrDeleteThroughStorage) {
		t.Fatalf("Delete of the proxy = %v, want %v", err, volume.ErrDeleteThroughStorage)
	}

	// A plugin the host did not start deletes nothing.
	_, stranger := newTestPlugin(t, ctx, hostBus, "", "spacewave-core")
	if err := stranger.DeleteVolume(ctx, "local/account"); !errors.Is(err, bldr_plugin.ErrNotHostPlugin) {
		t.Fatalf("delete by a plugin outside the host set = %v, want %v", err, bldr_plugin.ErrNotHostPlugin)
	}

	// The host keeps the volume while the plugin has it open.
	openCtx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	if err := selected.DeleteVolume(openCtx, "local/account"); err == nil {
		t.Fatal("the host deleted an open volume")
	}
	if got := files(); len(got) != 2 {
		t.Fatalf("host files %v after the refused deletes", got)
	}

	// Close the volume during a delete, which then removes only its file.
	deleted := make(chan error, 1)
	go func() { deleted <- selected.DeleteVolume(ctx, "local/account") }()
	closeVol()
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if got := files(); len(got) != 1 || !strings.Contains(got[0], "kept") {
		t.Fatalf("host files %v after the delete, want only the kept volume", got)
	}

	// A resumed delete finds the volume gone, which is no error.
	if err := selected.DeleteVolume(ctx, "local/account"); err != nil {
		t.Fatal(err)
	}
	if got := files(); len(got) != 1 {
		t.Fatalf("host files %v after the second delete", got)
	}
}
