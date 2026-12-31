// Package s4wave_plugin connects one plugin to another plugin's Resource SDK.
//
// ConnectPluginResources loads the target plugin, waits for it, and opens a
// resource client on its ResourceService. ConnectPluginInstanceResources does
// the same for one instance, such as one Space's installation. The returned
// PluginResources holds the plugin load and the client together, and Release
// ends both.
package s4wave_plugin

import (
	"context"
	"slices"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource "github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
)

const pluginResourceConnectAttempts = 3

// ConnectPluginResources connects to another plugin's resource service.
// It waits for the target plugin to be loaded, then creates a resource client.
// The caller must call Release on the returned PluginResources when done.
func ConnectPluginResources(
	ctx context.Context,
	b bus.Bus,
	pluginID string,
) (*PluginResources, error) {
	return connectPluginResources(ctx, b, pluginID, "", "")
}

// ConnectPluginInstanceResources connects to the plugin instance named by
// instanceKey, such as one Space's installation. An empty key selects the
// instance the bus loads by default. The caller must call Release.
func ConnectPluginInstanceResources(ctx context.Context, b bus.Bus, pluginID, instanceKey string) (*PluginResources, error) {
	return connectPluginResources(ctx, b, pluginID, instanceKey, "")
}

// ConnectPluginResourcesAtManifest connects to an exact retained executable in
// the installation instanceKey names, such as one Space's installation. An empty
// key selects the global binding. The caller releases both the resource
// connection and immutable plugin reference.
func ConnectPluginResourcesAtManifest(ctx context.Context, b bus.Bus, pluginID, instanceKey, manifestRoot string) (*PluginResources, error) {
	return connectPluginResources(ctx, b, pluginID, instanceKey, manifestRoot)
}

// connectPluginResources acquires a client within the selected executable's lifetime.
func connectPluginResources(ctx context.Context, b bus.Bus, pluginID, instanceKey, manifestRoot string) (*PluginResources, error) {
	var lastErr error
	for range pluginResourceConnectAttempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Wait for the target plugin to be loaded and get its SRPC client.
		var pluginClient srpc.Client
		var pluginRef directive.Reference
		var err error
		if manifestRoot == "" {
			pluginClient, pluginRef, err = bldr_plugin.ExPluginLoadInstancedWaitClient(ctx, b, pluginID, instanceKey, nil)
		} else {
			pluginClient, pluginRef, err = bldr_plugin.ExPluginLoadAtManifestWaitClient(ctx, b, pluginID, instanceKey, manifestRoot)
		}
		if err != nil {
			return nil, errors.Wrap(err, "load plugin")
		}

		// Create a ResourceService client from the plugin's SRPC client.
		resourceSvc := resource.NewSRPCResourceServiceClient(pluginClient)

		// Create the resource client (opens the persistent ResourceClient stream).
		resClient, err := resource_client.NewClient(ctx, resourceSvc)
		if err == nil {
			return &PluginResources{
				client:    resClient,
				pluginRef: pluginRef,
			}, nil
		}

		pluginRef.Release()
		lastErr = err
		if ctx.Err() != nil || !isTransientPluginResourceClientInitError(err) {
			return nil, errors.Wrap(err, "resource client")
		}
	}

	return nil, errors.Wrapf(
		lastErr,
		"resource client after %d attempts",
		pluginResourceConnectAttempts,
	)
}

// isTransientPluginResourceClientInitError reports whether the plugin went away
// before it answered the Resource client open, which fails either the send or
// the receive of the init message.
func isTransientPluginResourceClientInitError(err error) bool {
	return IsPluginDisconnect(err) && strings.Contains(err.Error(), "resource client init")
}

// IsPluginDisconnect reports whether err reads as the connection to a plugin
// ending, as when a redeploy replaces the plugin process. The cause arrives as
// text from the far side of an RPC, so the check matches text. A canceled
// caller reads the same way: check the caller's context first.
func IsPluginDisconnect(err error) bool {
	// A nil error is a live connection.
	if err == nil {
		return false
	}

	// Match the ways a stream reports that its peer ended. A read reports the
	// end as EOF, a write to the plugin's socket as a broken or closed pipe, and
	// a send after the plugin ended the call as ErrCompleted.
	msg := err.Error()
	return slices.ContainsFunc(pluginDisconnectCauses, func(cause string) bool {
		return strings.Contains(msg, cause)
	})
}

// pluginDisconnectCauses are the texts by which a stream or socket reports that
// the plugin at its far end is gone.
var pluginDisconnectCauses = []string{
	"context canceled",
	"stream reset",
	"EOF",
	"broken pipe",
	"closed pipe",
	"connection reset by peer",
	"use of closed network connection",
	srpc.ErrCompleted.Error(),
	srpc.ErrClosedBeforeCompletion.Error(),
}
