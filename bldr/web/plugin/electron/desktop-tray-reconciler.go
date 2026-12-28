package electron

import (
	"context"
	"errors"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/routine"
	desktop_tray "github.com/s4wave/spacewave/bldr/desktop/tray"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
	web_runtime "github.com/s4wave/spacewave/bldr/web/runtime"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

var (
	errDesktopTrayReconcilerEnded = errors.New("desktop tray reconciler ended")
	desktopTrayReconcilerBackoff  = &backoff.Backoff{
		BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
		Exponential: &backoff.Exponential{
			InitialInterval:     100,
			MaxInterval:         1200,
			RandomizationFactor: 0.1,
		},
	}
)

type desktopTrayMirroredRuntime struct {
	web_runtime.WebRuntime

	controller              *Controller
	reconcileDesktopTrayRaw func(context.Context, web_runtime.WebRuntime) error
}

type pluginHostDesktopTray struct {
	resources *resource_client.Client
	trayRef   resource_client.ResourceRef
	tray      desktop_tray.SRPCDesktopTrayResourceServiceClient
}

func (r *Controller) hasTrayBackgroundPresence() bool {
	return r.electronInit.GetDesktopPresencePolicy() == DesktopPresencePolicy_DESKTOP_PRESENCE_POLICY_TRAY_BACKGROUND
}

func (r *Controller) reconcileDesktopTray(
	ctx context.Context,
	rt web_runtime.WebRuntime,
) error {

	// Log the start of the desktop tray reconciler.
	r.le.Info("desktop tray reconciler starting")

	// Open the plugin-host desktop tray source resource.
	source, err := openPluginHostDesktopTray(ctx, r.bus)
	if err != nil {
		return err
	}
	defer source.Release()

	// Connect the desktop runtime resource client.
	targetResources, err := rt.ConnectDesktopRuntimeResourceClient(ctx)
	if err != nil {
		return err
	}
	defer targetResources.Release()

	// Get the root desktop tray resource client.
	rootRef := targetResources.AccessRootResource()
	defer rootRef.Release()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		return err
	}

	// Reconcile the plugin-host tray into the runtime target.
	trayTarget := desktop_tray.NewSRPCDesktopTrayResourceServiceClient(rootClient)
	err = desktop_tray.ReconcileDesktopTray(ctx, source.tray, trayTarget, targetResources)
	if err != nil && ctx.Err() != nil {
		return context.Canceled
	}
	return err
}

func (r *Controller) reconcileDesktopTrayUntilCanceled(
	ctx context.Context,
	rt web_runtime.WebRuntime,
) error {
	return runDesktopTrayReconcilerUntilCanceled(ctx, r.le, func(ctx context.Context) error {
		return r.reconcileDesktopTray(ctx, rt)
	})
}

func runDesktopTrayReconcilerUntilCanceled(
	ctx context.Context,
	le *logrus.Entry,
	reconcile func(context.Context) error,
) error {

	// Build the retry routine options for the reconciler.
	opts := []routine.Option{routine.WithRetry(desktopTrayReconcilerBackoff)}
	if le != nil {
		opts = append(opts, routine.WithExitLogger(le.WithField("routine", "desktop-tray-reconciler")))
	}

	// Run the reconciler routine until the context is canceled.
	rc := routine.NewRoutineContainer(opts...)
	rc.SetRoutine(func(ctx context.Context) error {
		err := reconcile(ctx)
		if ctx.Err() != nil {
			return context.Canceled
		}
		if err == nil {
			return errDesktopTrayReconcilerEnded
		}
		return err
	})
	rc.SetContext(ctx, false)

	// Wait for cancellation and stop the reconciler routine.
	<-ctx.Done()
	waitCh, _ := rc.SetRoutine(nil)
	if waitCh != nil {
		<-waitCh
	}
	rc.ClearContext()
	return context.Canceled
}

// Execute runs the web runtime and the tray reconciler until ctx cancels.
func (r *desktopTrayMirroredRuntime) Execute(ctx context.Context) error {

	// Run the web runtime and the tray reconciler under one context.
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()

	// Execute the web runtime in the background.
	runtimeErrCh := make(chan error, 1)
	go func() {
		runtimeErrCh <- r.WebRuntime.Execute(runCtx)
	}()

	// Execute the desktop tray reconciler in the background.
	trayErrCh := make(chan error, 1)
	go func() {
		trayErrCh <- r.executeDesktopTrayReconciler(runCtx)
	}()

	// Return the first terminal error from either routine.
	select {
	case err := <-runtimeErrCh:
		runCancel()
		trayErr := <-trayErrCh
		if err == context.Canceled && ctx.Err() != nil {
			return context.Canceled
		}
		if err == nil && trayErr != nil && trayErr != context.Canceled {
			return trayErr
		}
		if err == context.Canceled && trayErr != nil && trayErr != context.Canceled {
			return trayErr
		}
		return err
	case err := <-trayErrCh:
		runCancel()
		runtimeErr := <-runtimeErrCh
		if err == context.Canceled && ctx.Err() != nil {
			return context.Canceled
		}
		if err != nil && err != context.Canceled {
			return err
		}
		return runtimeErr
	}
}

// executeDesktopTrayReconciler runs the tray reconciler against the mirrored
// runtime.
func (r *desktopTrayMirroredRuntime) executeDesktopTrayReconciler(ctx context.Context) error {
	if r.reconcileDesktopTrayRaw != nil {
		return runDesktopTrayReconcilerUntilCanceled(ctx, r.controller.le, func(ctx context.Context) error {
			return r.reconcileDesktopTrayRaw(ctx, r.WebRuntime)
		})
	}
	return r.controller.reconcileDesktopTrayUntilCanceled(ctx, r.WebRuntime)
}

func openPluginHostDesktopTray(ctx context.Context, b bus.Bus) (*pluginHostDesktopTray, error) {

	// Connect to the plugin-host resource service over the bus.
	rpcClient := bifrost_rpc.NewBusClient(b)
	resourceService := bldr_resource.NewSRPCResourceServiceClientWithServiceID(
		rpcClient,
		bldr_plugin.HostServiceIDPrefix+bldr_resource.SRPCResourceServiceServiceID,
	)
	resources, err := resource_client.NewClient(ctx, resourceService)
	if err != nil {
		return nil, err
	}

	// Access the plugin-host root resource client.
	rootRef := resources.AccessRootResource()
	defer rootRef.Release()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		resources.Release()
		return nil, err
	}

	// Access the plugin-host desktop tray resource.
	hostService := sdk_plugin_host.NewSRPCPluginHostResourceServiceClient(rootClient)
	resp, err := hostService.AccessDesktopTray(ctx, &sdk_plugin_host.AccessDesktopTrayRequest{})
	if err != nil {
		resources.Release()
		return nil, err
	}

	// Build the tray resource client and return the handle.
	trayRef := resources.CreateResourceReference(resp.GetResourceId())
	trayClient, err := trayRef.GetClient()
	if err != nil {
		trayRef.Release()
		resources.Release()
		return nil, err
	}
	return &pluginHostDesktopTray{
		resources: resources,
		trayRef:   trayRef,
		tray:      desktop_tray.NewSRPCDesktopTrayResourceServiceClient(trayClient),
	}, nil
}

// Release releases the tray resource reference and client.
func (r *pluginHostDesktopTray) Release() {
	r.trayRef.Release()
	r.resources.Release()
}

// _ is a type assertion
var _ web_runtime.WebRuntime = (*desktopTrayMirroredRuntime)(nil)
