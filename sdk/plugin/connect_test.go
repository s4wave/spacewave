package s4wave_plugin

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	bus_inmem "github.com/aperturerobotics/controllerbus/bus/inmem"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource_server "github.com/s4wave/spacewave/resource/server"
	"github.com/sirupsen/logrus"
)

func TestIsTransientPluginResourceClientInitError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "pre init context canceled",
			err:  errors.New("receive resource client init: context canceled"),
			want: true,
		},
		{
			name: "pre init closed without a completion",
			err:  errors.New("receive resource client init: stream closed before the remote reported completion"),
			want: true,
		},
		{
			name: "pre init stream reset",
			err:  errors.New("receive resource client init: stream reset"),
			want: true,
		},
		{
			name: "pre init eof",
			err:  errors.New("receive resource client init: EOF"),
			want: true,
		},
		{
			name: "pre init closed pipe",
			err:  errors.New("send resource client init: io: read/write on closed pipe"),
			want: true,
		},
		{
			name: "pre init call ended by the plugin",
			err:  errors.New("send resource client init: unexpected packet after rpc was completed"),
			want: true,
		},
		{
			name: "pre init write to an ended process",
			err:  errors.New("receive resource client init: write unix /tmp/bldr-1/.pipe-a->: write: broken pipe"),
			want: true,
		},
		{
			name: "pre init reset by an ended process",
			err:  errors.New("receive resource client init: read unix @->/tmp/bldr-1/.pipe-a: read: connection reset by peer"),
			want: true,
		},
		{
			name: "stream start context canceled",
			err:  errors.New("start resource client stream: context canceled"),
			want: false,
		},
		{
			name: "post init server error",
			err:  errors.New("resource client: server rejected request"),
			want: false,
		},
		{
			name: "nil",
			err:  nil,
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := isTransientPluginResourceClientInitError(tc.err)
			if got != tc.want {
				t.Fatalf("isTransientPluginResourceClientInitError() = %v, want %v", got, tc.want)
			}
		})
	}
}

// pluginLoadRecorder answers LoadPlugin for "target" with client, and records
// the installation and executable root of each request.
type pluginLoadRecorder struct {
	client srpc.Client
	// mtx guards loads.
	mtx   sync.Mutex
	loads [][2]string
}

// GetControllerInfo returns the controller info.
func (c *pluginLoadRecorder) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/plugin-load-recorder", controller.MustParseVersion("0.0.1"), "records plugin loads")
}

// Execute waits for the controller to stop.
func (c *pluginLoadRecorder) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// HandleDirective records a LoadPlugin directive for the target plugin.
func (c *pluginLoadRecorder) HandleDirective(_ context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	// Match the target plugin.
	dir, ok := inst.GetDirective().(bldr_plugin.LoadPlugin)
	if !ok || dir.LoadPluginID() != "target" {
		return nil, nil
	}

	// Record the installation and root, then serve the plugin.
	c.mtx.Lock()
	c.loads = append(c.loads, [2]string{dir.LoadPluginInstanceKey(), dir.LoadPluginManifestRoot()})
	c.mtx.Unlock()
	return directive.R(directive.NewValueResolver([]bldr_plugin.LoadPluginValue{bldr_plugin.NewRunningPlugin(c.client)}), nil)
}

// Close releases the controller.
func (c *pluginLoadRecorder) Close() error { return nil }

// TestConnectPluginResourcesAtManifestKeepsInstallation checks that the exact
// executable connection loads the root in the installation it names, in the
// global binding when the key is empty, and that the other connection kinds
// keep their own selection.
func TestConnectPluginResourcesAtManifestKeepsInstallation(t *testing.T) {
	// Open a bus for the connections.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b := bus_inmem.NewBus(directive_controller.NewController(ctx, le))

	// Serve a plugin's resource service and answer its loads from the bus.
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(srpc.NewMux(), "").Register(mux); err != nil {
		t.Fatal(err)
	}
	recorder := &pluginLoadRecorder{client: srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))}
	release, err := b.AddController(ctx, recorder, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// connect opens a connection with open and returns the load it made.
	connect := func(open func() (*PluginResources, error)) [2]string {
		// Open the connection and release it with the test step.
		t.Helper()
		resources, err := open()
		if err != nil {
			t.Fatal(err)
		}
		defer resources.Release()

		// Read the load it made.
		recorder.mtx.Lock()
		defer recorder.mtx.Unlock()
		return recorder.loads[len(recorder.loads)-1]
	}

	// The exact executable loads in the installation named.
	if got := connect(func() (*PluginResources, error) {
		return ConnectPluginResourcesAtManifest(ctx, b, "target", "space/a", "root-1")
	}); got != [2]string{"space/a", "root-1"} {
		t.Fatalf("installation connection loaded %v, want space/a at root-1", got)
	}

	// An empty installation selects the global binding at the same root.
	if got := connect(func() (*PluginResources, error) {
		return ConnectPluginResourcesAtManifest(ctx, b, "target", "", "root-1")
	}); got != [2]string{"", "root-1"} {
		t.Fatalf("global connection loaded %v, want the global binding at root-1", got)
	}

	// An unpinned instance connection names no root.
	if got := connect(func() (*PluginResources, error) {
		return ConnectPluginInstanceResources(ctx, b, "target", "space/a")
	}); got != [2]string{"space/a", ""} {
		t.Fatalf("instance connection loaded %v, want space/a with no root", got)
	}
}
