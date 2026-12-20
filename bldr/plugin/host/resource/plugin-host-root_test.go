package plugin_host_resource

import (
	"context"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	desktop_tray "github.com/s4wave/spacewave/bldr/desktop/tray"
	plugin_host_root "github.com/s4wave/spacewave/bldr/plugin/host/root"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
)

func TestPluginHostRootReportsInitialCapabilityRegistrationTerminalState(t *testing.T) {
	// Verify completed capability registration reports success when the plugin root is released.
	ctx := t.Context()
	hostRoot := plugin_host_root.NewRoot()
	var completed []bool
	pluginRoot := NewPluginHostRoot(
		nil,
		"test-plugin",
		"main",
		nil,
		nil,
		nil,
		hostRoot,
		"atoms",
		"volume",
		func(complete bool) {
			completed = append(completed, complete)
		},
	)
	if _, err := pluginRoot.CompleteInitialCapabilityRegistration(
		ctx,
		&sdk_plugin_host.CompleteInitialCapabilityRegistrationRequest{},
	); err != nil {
		t.Fatal(err)
	}
	pluginRoot.Release()
	if len(completed) != 1 || !completed[0] {
		t.Fatalf("completion reports = %v, want [true]", completed)
	}

	// Verify releasing an incomplete plugin root reports unsuccessful registration.
	completed = nil
	pluginRoot = NewPluginHostRoot(
		nil,
		"test-plugin",
		"main",
		nil,
		nil,
		nil,
		hostRoot,
		"atoms",
		"volume",
		func(complete bool) {
			completed = append(completed, complete)
		},
	)
	pluginRoot.Release()
	if len(completed) != 1 || completed[0] {
		t.Fatalf("release reports = %v, want [false]", completed)
	}
}

func TestPluginHostRootAccessDesktopTrayUsesProcessLifetimeRoot(t *testing.T) {
	// Serve a plugin root that accesses the process-lifetime desktop tray.
	ctx := t.Context()
	hostRoot := plugin_host_root.NewRoot()
	pluginRoot := NewPluginHostRoot(nil, "test-plugin", "main", nil, nil, nil, hostRoot, "atoms", "volume", nil)
	client, rootClient := newTestResourceClient(t, pluginRoot.GetMux())

	// Access the desktop tray through the plugin host service.
	resp, err := sdk_plugin_host.NewSRPCPluginHostResourceServiceClient(rootClient).AccessDesktopTray(
		ctx,
		&sdk_plugin_host.AccessDesktopTrayRequest{},
	)
	if err != nil {
		t.Fatal(err)
	}
	trayRef := client.CreateResourceReference(resp.GetResourceId())
	defer trayRef.Release()
	trayClient, err := trayRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	tray := desktop_tray.NewSRPCDesktopTrayResourceServiceClient(trayClient)

	// Register a tray entry through the accessed tray.
	regResp, err := tray.RegisterDesktopTrayEntry(ctx, &desktop_tray.RegisterDesktopTrayEntryRequest{
		Entry: &desktop_tray.DesktopTrayEntry{
			Id:      "status",
			Kind:    desktop_tray.DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_STATUS,
			Label:   "Runtime",
			Enabled: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify the tray entry survives release of the accessing plugin root.
	pluginRoot.Release()
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	strm, err := tray.WatchDesktopTray(watchCtx, &desktop_tray.WatchDesktopTrayRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(recvDesktopTrayState(t, strm).GetEntries()); n != 1 {
		t.Fatalf("expected host root entry to survive plugin root release, got %d", n)
	}

	// Release the tray registration and verify its entry disappears.
	client.CreateResourceReference(regResp.GetResourceId()).Release()
	if n := len(recvDesktopTrayState(t, strm).GetEntries()); n != 0 {
		t.Fatalf("expected registration release to remove entry, got %d", n)
	}
}

// newTestResourceClient serves root through a real Resource server over an
// in-memory pipe and returns the client with its root resource client.
func newTestResourceClient(t *testing.T, root srpc.Invoker) (*resource_client.Client, srpc.Client) {
	t.Helper()
	serverMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(root, "").Register(serverMux); err != nil {
		t.Fatal(err)
	}
	client, err := resource_client.NewClient(
		t.Context(),
		resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(serverMux)))),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Release)
	rootRef := client.AccessRootResource()
	t.Cleanup(rootRef.Release)
	rootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	return client, rootClient
}

// recvDesktopTrayState reads the next tray state from a watch.
func recvDesktopTrayState(
	t *testing.T,
	strm desktop_tray.SRPCDesktopTrayResourceService_WatchDesktopTrayClient,
) *desktop_tray.DesktopTrayState {
	t.Helper()
	resp, err := strm.Recv()
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetState()
}
