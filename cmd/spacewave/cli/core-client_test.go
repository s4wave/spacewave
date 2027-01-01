//go:build !js

package spacewave_cli

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus/inmem"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	"github.com/aperturerobotics/starpc/srpc"
	device_flowgraph "github.com/s4wave/spacewave/core/device/flowgraph"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
	"github.com/sirupsen/logrus"
)

// restartingCore serves the daemon's Resource root. A restart ends every
// stream of the running core, and later streams reach the next one.
type restartingCore struct {
	s4wave_root.SRPCRootResourceServiceServer
	// listed receives a value for each read or watch of the session list.
	listed chan struct{}

	// mtx guards the fields below, which belong to the running core.
	mtx  sync.Mutex
	ctx  context.Context
	stop context.CancelFunc
	mux  srpc.Mux
}

// newRestartingCore starts the first core.
func newRestartingCore(t *testing.T) *restartingCore {
	c := &restartingCore{listed: make(chan struct{}, 16), stop: func() {}}
	c.restart(t)
	t.Cleanup(c.stop)
	return c
}

// restart replaces the running core.
func (c *restartingCore) restart(t *testing.T) {
	// Build the Resource server of the next core.
	t.Helper()
	root, mux := srpc.NewMux(), srpc.NewMux()
	if err := s4wave_root.SRPCRegisterRootResourceService(root, c); err != nil {
		t.Fatal(err)
	}
	if err := resource_server.NewResourceServer(root, "").Register(mux); err != nil {
		t.Fatal(err)
	}

	// Stop the running core and route later streams to the next.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.stop()
	c.ctx, c.stop = context.WithCancel(context.Background())
	c.mux = mux
}

// InvokeMethod serves the stream on the running core until it stops.
func (c *restartingCore) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Close the stream when its core stops.
	c.mtx.Lock()
	ctx, mux := c.ctx, c.mux
	c.mtx.Unlock()
	defer context.AfterFunc(ctx, func() { _ = strm.Close() })()
	return mux.InvokeMethod(serviceID, methodID, strm)
}

// WatchSessions reports the watch, sends an empty list and holds the stream.
func (c *restartingCore) WatchSessions(_ *s4wave_root.WatchSessionsRequest, strm s4wave_root.SRPCRootResourceService_WatchSessionsStream) error {
	c.listed <- struct{}{}
	if err := strm.Send(&s4wave_root.WatchSessionsResponse{}); err != nil {
		return err
	}
	<-strm.Context().Done()
	return nil
}

// ListSessions reports the read and returns an empty list.
func (c *restartingCore) ListSessions(context.Context, *s4wave_root.ListSessionsRequest) (*s4wave_root.ListSessionsResponse, error) {
	c.listed <- struct{}{}
	return &s4wave_root.ListSessionsResponse{}, nil
}

// expectListed waits for a task to read the session list of the running core.
func (c *restartingCore) expectListed(t *testing.T, when string) {
	t.Helper()
	select {
	case <-c.listed:
	case <-time.After(20 * time.Second):
		t.Fatalf("no task read the session list %s", when)
	}
}

// TestBackgroundTasksFollowRestartedCore restarts core under each background
// task that follows the session list. The task must watch the new core's list.
func TestBackgroundTasksFollowRestartedCore(t *testing.T) {
	le := logrus.NewEntry(logrus.New())
	for _, task := range []struct {
		name  string
		start func(ctx context.Context, t *testing.T, background *sync.WaitGroup, core srpc.Invoker)
	}{
		{"session keeper", func(ctx context.Context, t *testing.T, background *sync.WaitGroup, core srpc.Invoker) {
			startLocalSessionKeeper(ctx, background, le, t.TempDir(), "", core)
		}},
		{"flowgraph reconciler", func(ctx context.Context, t *testing.T, background *sync.WaitGroup, core srpc.Invoker) {
			statePath := t.TempDir()
			store, err := device_policy.NewPolicyStore(statePath)
			if err != nil {
				t.Fatal(err)
			}
			b := inmem.NewBus(directive_controller.NewController(ctx, le))
			startFlowgraphReconciler(ctx, background, le, statePath, b, core, store, device_flowgraph.NewForgeWorkerWatch(), newDaemonIdleTracker(time.Hour, func() {}))
		}},
	} {
		t.Run(task.name, func(t *testing.T) {
			// Run the task until the test ends.
			ctx, cancel := context.WithCancel(t.Context())
			var background sync.WaitGroup
			defer background.Wait()
			defer cancel()
			core := newRestartingCore(t)
			task.start(ctx, t, &background, core)

			// Restart core under its watch.
			core.expectListed(t, "on the first core")
			core.restart(t)
			core.expectListed(t, "after core restarted")
		})
	}
}

// TestDeviceUpdateProjectionFollowsRestartedCore restarts core between two
// updates, each of which must look for the Device's session on the core that
// runs then.
func TestDeviceUpdateProjectionFollowsRestartedCore(t *testing.T) {
	// Record a completed Device setup.
	statePath := t.TempDir()
	if err := (&deviceSetupRecord{
		SetupState:      deviceSetupStateSessionReady,
		PeerID:          "peer-device",
		ResourceID:      "c3BhY2UtMQ==",
		AccountID:       "account",
		SessionID:       "session",
		DeviceObjectKey: "devices/build-host",
	}).write(statePath); err != nil {
		t.Fatal(err)
	}

	// Project updates until the test ends.
	ctx, cancel := context.WithCancel(t.Context())
	var background sync.WaitGroup
	defer background.Wait()
	defer cancel()
	core := newRestartingCore(t)
	updates := make(chan deviceUpdate)
	background.Go(func() {
		runDeviceUpdateProjection(ctx, logrus.NewEntry(logrus.New()), statePath, core, updates)
	})
	update := func(*s4wave_device.Device, time.Time) (s4wave_device.DeviceUpdateState, *s4wave_device.DeviceStatus) {
		return s4wave_device.DeviceUpdateState_DEVICE_UPDATE_STATE_IDLE, nil
	}

	// Send one update to each core.
	updates <- update
	core.expectListed(t, "for the first update")
	core.restart(t)
	updates <- update
	core.expectListed(t, "for an update after core restarted")
}
