package resource_quickstart_registry

import (
	"context"
	"sync"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/core/resource/registration"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	plugin_registration "github.com/s4wave/spacewave/sdk/plugin/registration"
	s4wave_quickstart_registry "github.com/s4wave/spacewave/sdk/quickstart/registry"
	"github.com/sirupsen/logrus"
)

// loadRequest is one LoadPlugin directive a recordingPluginLoad saw.
type loadRequest struct {
	// pluginID is the requested plugin.
	pluginID string
	// instanceKey is the requested installation, empty for the global binding.
	instanceKey string
	// manifestRoot is the requested executable, empty when unpinned.
	manifestRoot string
}

// recordingPluginLoad answers LoadPlugin for test-plugin with client and
// records each request.
type recordingPluginLoad struct {
	client srpc.Client
	// mtx guards requests.
	mtx      sync.Mutex
	requests []loadRequest
}

// GetControllerInfo returns the controller info.
func (c *recordingPluginLoad) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/quickstart-recording-plugin-load", controller.MustParseVersion("0.0.1"), "records quickstart plugin loads")
}

// Execute waits for the controller to stop.
func (c *recordingPluginLoad) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// HandleDirective records a LoadPlugin directive and serves the plugin.
func (c *recordingPluginLoad) HandleDirective(_ context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	// Match a LoadPlugin directive for the test plugin.
	dir, ok := inst.GetDirective().(bldr_plugin.LoadPlugin)
	if !ok || dir.LoadPluginID() != "test-plugin" {
		return nil, nil
	}

	// Record the request and serve the plugin.
	c.mtx.Lock()
	c.requests = append(c.requests, loadRequest{pluginID: dir.LoadPluginID(), instanceKey: dir.LoadPluginInstanceKey(), manifestRoot: dir.LoadPluginManifestRoot()})
	c.mtx.Unlock()
	return directive.R(directive.NewValueResolver([]bldr_plugin.LoadPluginValue{bldr_plugin.NewRunningPlugin(c.client)}), nil)
}

// Close releases the controller.
func (c *recordingPluginLoad) Close() error { return nil }

// last returns the most recent request.
func (c *recordingPluginLoad) last(t *testing.T) loadRequest {
	// Read the newest request under the lock.
	t.Helper()
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if len(c.requests) == 0 {
		t.Fatal("the quickstart connection loaded no plugin")
	}
	return c.requests[len(c.requests)-1]
}

// TestExecuteQuickstartPinsExecutableInItsInstallation checks that executing a
// Quickstart loads the registration's exact executable in the installation that
// registered it, and in the global binding for a global registration. A Space's
// own registration wins over a global one of the same name, and another Space
// keeps the global one.
func TestExecuteQuickstartPinsExecutableInItsInstallation(t *testing.T) {
	// Open a testbed Space engine.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Serve a plugin whose seed does nothing, since only the connection is
	// under test.
	handler := &errorCodeHandler{seed: func(*s4wave_quickstart_registry.SeedQuickstartRequest) (*s4wave_quickstart_registry.SeedQuickstartResponse, error) {
		return &s4wave_quickstart_registry.SeedQuickstartResponse{}, nil
	}}
	pluginRoot := srpc.NewMux()
	if err := s4wave_quickstart_registry.SRPCRegisterQuickstartHandlerService(pluginRoot, handler); err != nil {
		t.Fatal(err)
	}
	pluginResourceMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(pluginRoot, "").Register(pluginResourceMux); err != nil {
		t.Fatal(err)
	}
	load := &recordingPluginLoad{client: srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginResourceMux)))}

	// Answer plugin loads from the bus, recording each.
	rel, err := tb.Bus.AddController(ctx, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Serve the registry's registration root, as the core Resource root does,
	// and open a Resource client on it.
	groups := registration.NewRegistry()
	registry := NewQuickstartRegistryResource(le, tb.Bus, groups)
	root := srpc.NewMux(registry.GetMux())
	if err := groups.Register(root); err != nil {
		t.Fatal(err)
	}
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(root, "").Register(mux); err != nil {
		t.Fatal(err)
	}
	client, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()

	// Reach the root Resource that serves the registration methods.
	rootRef := client.AccessRootResource()
	defer rootRef.Release()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}

	// admit registers the Quickstart through a prepared generation of the
	// plugin at manifestRoot in the installation instanceKey, and activates it.
	admit := func(instanceKey, manifestRoot string) {
		// Prepare the generation and reach its client.
		t.Helper()
		prepared, err := plugin_registration.NewSRPCRegistrationServiceClient(rootClient).Prepare(ctx, &plugin_registration.PrepareRequest{
			PluginId: "test-plugin", ManifestRoot: manifestRoot, InstanceKey: instanceKey,
		})
		if err != nil {
			t.Fatal(err)
		}
		ref := client.CreateResourceReference(prepared.GetResourceId())
		t.Cleanup(ref.Release)
		generation, err := ref.GetClient()
		if err != nil {
			t.Fatal(err)
		}

		// Register the Quickstart in it and admit the generation.
		if _, err := s4wave_quickstart_registry.NewSRPCQuickstartRegistryResourceServiceClient(generation).RegisterQuickstart(ctx, &s4wave_quickstart_registry.RegisterQuickstartRequest{Registration: testRegistration()}); err != nil {
			t.Fatal(err)
		}
		if _, err := plugin_registration.NewSRPCGenerationServiceClient(generation).Activate(ctx, &plugin_registration.ActivateRequest{}); err != nil {
			t.Fatal(err)
		}
	}

	// Register a global Quickstart pinned to one executable, and the same
	// Quickstart for the installation "space/a", pinned to another.
	admit("", "global-root")
	admit("space/a", "scoped-root")
	resourceCtx := &testQuickstartResourceClientContext{ctx: ctx, values: map[uint32]any{}}

	// execute runs the Quickstart in the Space whose engine ID is engineID, and
	// returns the load it made.
	execute := func(engineID string) loadRequest {
		t.Helper()
		const spaceResourceID uint32 = 7
		resourceCtx.values[spaceResourceID] = resource_space.NewSpaceResourceWithSessionPeerID(le, tb.Bus, &testQuickstartSpaceBody{
			engine:   tb.Engine,
			engineID: engineID,
			bucketID: tb.EngineBucketID,
		}, tb.Volume.GetPeerID().String())
		_, err := registry.ExecuteQuickstart(
			resource_server.WithResourceClientContext(ctx, resourceCtx),
			&s4wave_quickstart_registry.ExecuteQuickstartRequest{QuickstartId: "notes-blog", SpaceResourceId: spaceResourceID},
		)
		if err != nil {
			t.Fatal(err)
		}
		return load.last(t)
	}

	// The Space's installation wins and keeps its executable root.
	if got := execute("space/a"); got != (loadRequest{pluginID: "test-plugin", instanceKey: "space/a", manifestRoot: "scoped-root"}) {
		t.Fatalf("Space A loaded %+v, want its installation's pinned executable", got)
	}

	// Another Space runs the global registration in the global binding.
	if got := execute("space/b"); got != (loadRequest{pluginID: "test-plugin", instanceKey: "", manifestRoot: "global-root"}) {
		t.Fatalf("Space B loaded %+v, want the global pinned executable", got)
	}
}
