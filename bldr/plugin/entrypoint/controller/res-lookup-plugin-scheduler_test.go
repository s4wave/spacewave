package plugin_entrypoint_controller

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/bus/inmem"
	cdc "github.com/aperturerobotics/controllerbus/directive/controller"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ccontainer"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	"github.com/sirupsen/logrus"
)

// testHostScheduler is a host scheduler with a settable status snapshot.
type testHostScheduler struct {
	// restarted holds "plugin@instance" for each restart.
	restarted []string
	statusCtr *ccontainer.CContainer[*bldr_plugin.PluginStatusSnapshot]
}

func (s *testHostScheduler) GetInstanceKey() string {
	return ""
}

// PluginStatus returns the current plugin status snapshot.
func (s *testHostScheduler) PluginStatus() *bldr_plugin.PluginStatusSnapshot {
	return s.statusCtr.GetValue()
}

// AwaitPluginStatus waits for a snapshot accepted by valid.
func (s *testHostScheduler) AwaitPluginStatus(
	ctx context.Context,
	valid func(*bldr_plugin.PluginStatusSnapshot) (bool, error),
) (*bldr_plugin.PluginStatusSnapshot, error) {
	return s.statusCtr.WaitValueWithValidator(ctx, valid, nil)
}

// WaitPluginStatusChange waits until the scheduler's status differs from previous.
func (s *testHostScheduler) WaitPluginStatusChange(
	ctx context.Context,
	previous *bldr_plugin.PluginStatusSnapshot,
) (*bldr_plugin.PluginStatusSnapshot, error) {
	return s.statusCtr.WaitValueChange(ctx, previous, nil)
}

// RestartPlugin records the restart and reports the plugin as loaded.
func (s *testHostScheduler) RestartPlugin(_ context.Context, pluginID, instanceKey string) (bool, error) {
	s.restarted = append(s.restarted, pluginID+"@"+instanceKey)
	return true, nil
}

// TestLookupPluginSchedulerStreamsHostStatus checks that a plugin sees its
// host scheduler's plugin status, including later changes.
func TestLookupPluginSchedulerStreamsHostStatus(t *testing.T) {
	// Bound the test and build a logger for the plugin host and controller.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Run a plugin host server with a settable status snapshot over an in-memory SRPC pipe.
	hostBus := inmem.NewBus(cdc.NewController(ctx, le))
	scheduler := &testHostScheduler{
		statusCtr: ccontainer.NewCContainer(&bldr_plugin.PluginStatusSnapshot{}),
	}
	host := plugin_host.NewPluginHostServer(ctx, hostBus, le, plugin_host.PluginHostServerConfig{
		PluginID:  "spacewave-core",
		Scheduler: scheduler,
	})
	mux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPluginHost(mux, host); err != nil {
		t.Fatal(err)
	}
	hostClient := bldr_plugin.NewSRPCPluginHostClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))

	// Add the plugin entrypoint controller against the host client.
	pluginBus := inmem.NewBus(cdc.NewController(ctx, le))
	meta := &bldr_plugin.PluginMeta{PluginId: "spacewave-core"}
	rel, err := pluginBus.AddController(ctx, NewController(pluginBus, le, meta, hostClient), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Resolve LookupPluginScheduler and expect the root host scheduler.
	vals, _, ref, err := bus.ExecCollectValues[bldr_plugin.LookupPluginSchedulerValue](
		ctx, pluginBus, bldr_plugin.NewLookupPluginScheduler(), false, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	if len(vals) != 1 || vals[0].GetInstanceKey() != "" {
		t.Fatalf("schedulers = %v, want the root host scheduler", vals)
	}

	// Publish a running plugin snapshot through the host scheduler.
	scheduler.statusCtr.SetValue(&bldr_plugin.PluginStatusSnapshot{
		Plugins: []*bldr_plugin.PluginStatus{{
			PluginId:    "spacewave-notes",
			InstanceKey: "space/local/account/space",
			State:       bldr_plugin.PluginState_PluginState_RUNNING,
		}},
	})

	// Wait for the scheduler to stream the running plugin status.
	got, err := vals[0].AwaitPluginStatus(
		ctx,
		func(status *bldr_plugin.PluginStatusSnapshot) (bool, error) {
			return len(status.GetPlugins()) != 0, nil
		})
	if err != nil {
		t.Fatal(err)
	}

	// Assert the streamed status reports the running spacewave-notes plugin.
	if plugin := got.GetPlugins()[0]; plugin.GetPluginId() != "spacewave-notes" ||
		plugin.GetState() != bldr_plugin.PluginState_PluginState_RUNNING {
		t.Fatalf("plugin status = %v, want running spacewave-notes", plugin)
	}
}

// TestLookupPluginSchedulerRestartsPlugin checks that a plugin the host starts
// itself can restart a plugin loaded for a Space, and that the host refuses
// every other caller and target.
func TestLookupPluginSchedulerRestartsPlugin(t *testing.T) {
	// Bound the test and serve a host scheduler to callers of each kind.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	scheduler := &testHostScheduler{statusCtr: ccontainer.NewCContainer(&bldr_plugin.PluginStatusSnapshot{})}
	lookup := func(callerID string) bldr_plugin.PluginScheduler {
		// Serve the caller's plugin host.
		mux := srpc.NewMux()
		if err := bldr_plugin.SRPCRegisterPluginHost(mux, plugin_host.NewPluginHostServer(
			ctx, inmem.NewBus(cdc.NewController(ctx, le)), le, plugin_host.PluginHostServerConfig{
				PluginID:            callerID,
				Scheduler:           scheduler,
				HostExportPluginIDs: []string{"spacewave-core", "web"},
			},
		)); err != nil {
			t.Fatal(err)
		}
		hostClient := bldr_plugin.NewSRPCPluginHostClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))

		// Look the host's scheduler up from the caller's bus.
		b := inmem.NewBus(cdc.NewController(ctx, le))
		rel, err := b.AddController(ctx, NewController(b, le, &bldr_plugin.PluginMeta{PluginId: callerID}, hostClient), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rel)
		vals, _, ref, err := bus.ExecCollectValues[bldr_plugin.LookupPluginSchedulerValue](
			ctx, b, bldr_plugin.NewLookupPluginScheduler(), true, nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ref.Release)
		return vals[0]
	}

	// Refuse a Space's plugin, even for its own instance.
	if _, err := lookup("notes").RestartPlugin(ctx, "notes", "space"); err == nil {
		t.Fatal("a plugin the host did not start restarted a plugin")
	}

	// Refuse a host plugin as the target, and a target without an instance.
	core := lookup("spacewave-core")
	if _, err := core.RestartPlugin(ctx, "web", "space"); err == nil {
		t.Fatal("restarted a host plugin")
	}
	if _, err := core.RestartPlugin(ctx, "notes", ""); err == nil {
		t.Fatal("restarted a plugin without an instance")
	}

	// Restart a Space's plugin from the plugin that runs the Space.
	loaded, err := core.RestartPlugin(ctx, "notes", "space")
	if err != nil || !loaded {
		t.Fatalf("restart = %v, %v", loaded, err)
	}
	if want := []string{"notes@space"}; !slices.Equal(scheduler.restarted, want) {
		t.Fatalf("restarted %v, want %v", scheduler.restarted, want)
	}
}
