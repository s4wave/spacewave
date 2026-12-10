//go:build !js

package proxy

import (
	"context"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/core/daemon"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_rpc_client "github.com/s4wave/spacewave/db/unixfs/rpc/client"
	s4wave_mount "github.com/s4wave/spacewave/sdk/mount"
	"github.com/sirupsen/logrus"
)

// PluginAssetsController resolves AccessUnixFS directives for Space plugins
// hosted by an external Spacewave daemon (such as glados-web) by opening
// plugin-assets/{plugin-id} through the daemon's Space World TypedObject API.
type PluginAssetsController struct {
	// le logs plugin asset proxy resolution and failures.
	le *logrus.Entry
	// target is the external Spacewave daemon RuntimeTarget.
	target RuntimeTarget
	// localPlugins lists plugin IDs owned by the local devtool scheduler.
	localPlugins map[string]struct{}
}

// NewPluginAssetsController constructs a controller that forwards non-local
// plugin-assets and plugin-dist AccessUnixFS directives to targetURI.
func NewPluginAssetsController(
	le *logrus.Entry,
	targetURI string,
	localPluginIDs []string,
) (*PluginAssetsController, error) {
	// Parse the daemon RuntimeTarget and index local plugin IDs for fast lookup.
	target, err := ParseRuntimeTarget(targetURI)
	if err != nil {
		return nil, err
	}
	local := make(map[string]struct{}, len(localPluginIDs))
	for _, id := range localPluginIDs {
		local[id] = struct{}{}
	}
	return &PluginAssetsController{
		le:           le,
		target:       target,
		localPlugins: local,
	}, nil
}

// GetControllerInfo returns controller metadata for controllerbus registration.
func (c *PluginAssetsController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID+"/assets", Version, "proxy Space plugin assets from external daemon")
}

// Execute runs until ctx is cancelled.
func (c *PluginAssetsController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// Close satisfies controller.Controller.
func (c *PluginAssetsController) Close() error {
	return nil
}

// HandleDirective resolves AccessUnixFS for non-local plugin-assets and plugin-dist IDs.
func (c *PluginAssetsController) HandleDirective(
	ctx context.Context,
	di directive.Instance,
) ([]directive.Resolver, error) {
	// Inspect only AccessUnixFS directives targeting a plugin filesystem.
	dir, ok := di.GetDirective().(unixfs_access.AccessUnixFS)
	if !ok {
		return nil, nil
	}
	unixfsID := dir.AccessUnixFSID()
	artifactID, matchedPrefix := bldr_plugin.ParsePluginUnixfsID(unixfsID)
	if matchedPrefix == "" || artifactID == "" {
		return nil, nil
	}
	pluginID, _, err := bldr_plugin.ParsePluginArtifactID(artifactID, false)
	if err != nil {
		return nil, nil
	}

	// Leave local devtool plugins to the local plugin host scheduler.
	if _, isLocal := c.localPlugins[pluginID]; isLocal {
		return nil, nil
	}
	return directive.R(&pluginAssetsResolver{c: c, unixfsID: unixfsID}, nil)
}

// pluginAssetsResolver emits an AccessUnixFSFunc backed by the daemon's Space World.
type pluginAssetsResolver struct {
	// c owns the daemon RuntimeTarget and logger.
	c *PluginAssetsController
	// unixfsID is the full plugin-assets/{plugin-id} or plugin-dist/{plugin-id} key.
	unixfsID string
}

// Resolve emits one AccessUnixFSValue that opens the plugin filesystem from the daemon.
func (r *pluginAssetsResolver) Resolve(ctx context.Context, handler directive.ResolverHandler) error {
	// Provide a lazy handle opener that dials the daemon and resolves across its Spaces.
	accessFn := func(
		accessCtx context.Context,
		released func(),
	) (*unixfs.FSHandle, func(), error) {
		return r.c.openPluginUnixFS(accessCtx, r.unixfsID, released)
	}
	_, _ = handler.AddValue(accessFn)
	return nil
}

// openPluginUnixFS locates unixfsID in one of the daemon's Spaces and returns its FSHandle.
func (c *PluginAssetsController) openPluginUnixFS(
	ctx context.Context,
	unixfsID string,
	released func(),
) (*unixfs.FSHandle, func(), error) {
	// Connect to the daemon and enumerate Spaces on the active Session.
	conn, err := c.target.Dial(ctx)
	if err != nil {
		return nil, nil, errors.Wrapf(err, "dial daemon %s for %s", c.target.Raw, unixfsID)
	}
	dClient, err := daemon.NewClient(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, errors.Wrapf(err, "init daemon client for %s", unixfsID)
	}
	sess, err := s4wave_mount.Session(ctx, dClient.Resources(), dClient.Root(), 0)
	if err != nil {
		dClient.Close()
		return nil, nil, errors.Wrapf(err, "open daemon session for %s", unixfsID)
	}
	spaces, err := s4wave_mount.ListSpaces(ctx, sess)
	if err != nil {
		sess.Release()
		dClient.Close()
		return nil, nil, errors.Wrapf(err, "list daemon spaces for %s", unixfsID)
	}

	// Probe each Space's World for the requested plugin-assets or plugin-dist key.
	var lastErr error
	for _, sp := range spaces {
		spaceID := sp.GetEntry().GetRef().GetProviderResourceRef().GetId()
		if spaceID == "" {
			continue
		}
		spaceSvc, relSpace, err := s4wave_mount.Space(ctx, dClient.Resources(), sess, spaceID)
		if err != nil {
			lastErr = err
			continue
		}
		engine, err := s4wave_mount.WorldEngine(ctx, dClient.Resources(), spaceSvc)
		if err != nil {
			relSpace()
			lastErr = err
			continue
		}
		resRef, fsRPCClient, err := s4wave_mount.TypedObject(ctx, dClient.Resources(), engine, unixfsID)
		if err != nil {
			engine.Release()
			relSpace()
			lastErr = err
			continue
		}
		fsHandle, err := unixfs_rpc_client.BuildFSHandle(ctx, unixfs_rpc.NewSRPCFSCursorServiceClient(fsRPCClient))
		if err != nil {
			resRef.Release()
			engine.Release()
			relSpace()
			lastErr = err
			continue
		}
		if released != nil {
			fsHandle.AddReleaseCallback(released)
		}
		cleanup := func() {
			// Release the filesystem handle and daemon session resources in reverse order.
			fsHandle.Release()
			resRef.Release()
			engine.Release()
			relSpace()
			sess.Release()
			dClient.Close()
		}
		return fsHandle, cleanup, nil
	}

	// Clean up daemon resources when no Space held the requested plugin filesystem.
	sess.Release()
	dClient.Close()
	if lastErr != nil {
		return nil, nil, errors.Wrapf(lastErr, "plugin filesystem %s not found in daemon spaces", unixfsID)
	}
	return nil, nil, errors.Errorf("plugin filesystem %s not found in daemon spaces", unixfsID)
}

// _ is a type assertion.
var _ controller.Controller = (*PluginAssetsController)(nil)
var _ directive.Resolver = (*pluginAssetsResolver)(nil)
