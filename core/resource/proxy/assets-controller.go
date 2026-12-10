//go:build !js

package proxy

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/core/daemon"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	"github.com/s4wave/spacewave/net/hash"
	s4wave_mount "github.com/s4wave/spacewave/sdk/mount"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"github.com/sirupsen/logrus"
)

// PluginAssetsController resolves AccessUnixFS directives for Space plugins
// hosted by an external Spacewave daemon (such as glados-web) by reading their
// content-addressed Manifest and AssetsFsRef directly from the Space World's
// block store over the daemon's ResourceService.
type PluginAssetsController struct {
	// le logs plugin asset proxy resolution and failures.
	le *logrus.Entry
	// target is the external Spacewave daemon RuntimeTarget.
	target RuntimeTarget
	// localPlugins lists plugin IDs owned by the local devtool scheduler.
	localPlugins map[string]struct{}
	// spaceCacheMtx guards spaceCache mapping unixfsID -> winning Space ID.
	spaceCacheMtx sync.RWMutex
	// spaceCache remembers which daemon Space owns each plugin unixfsID.
	spaceCache map[string]string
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
		spaceCache:   make(map[string]string),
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
	pluginID, manifestRoot, err := bldr_plugin.ParsePluginArtifactID(artifactID, false)
	if err != nil || manifestRoot == "" {
		return nil, nil
	}

	// Leave local devtool plugins to the local plugin host scheduler.
	if _, isLocal := c.localPlugins[pluginID]; isLocal {
		return nil, nil
	}
	return directive.R(&pluginAssetsResolver{
		c:             c,
		unixfsID:      unixfsID,
		matchedPrefix: matchedPrefix,
		manifestRoot:  manifestRoot,
	}, nil)
}

// pluginAssetsResolver emits an AccessUnixFSFunc backed by the daemon's Space World.
type pluginAssetsResolver struct {
	// c owns the daemon RuntimeTarget and logger.
	c *PluginAssetsController
	// unixfsID is the full plugin-assets/{plugin-id} or plugin-dist/{plugin-id} key.
	unixfsID string
	// matchedPrefix selects assets vs dist filesystem root inside the manifest.
	matchedPrefix string
	// manifestRoot is the base58 hash of the pinned Manifest block.
	manifestRoot string
}

// Resolve emits one AccessUnixFSValue that opens the plugin filesystem from the daemon.
func (r *pluginAssetsResolver) Resolve(ctx context.Context, handler directive.ResolverHandler) error {
	// Provide a lazy handle opener that dials the daemon and reads the pinned manifest root.
	accessFn := func(
		accessCtx context.Context,
		released func(),
	) (*unixfs.FSHandle, func(), error) {
		return r.c.openPluginUnixFS(accessCtx, r.unixfsID, r.matchedPrefix, r.manifestRoot, released)
	}
	_, _ = handler.AddValue(accessFn)
	return nil
}

// openPluginUnixFS locates manifestRoot in one of the daemon's Spaces and returns its FSHandle.
func (c *PluginAssetsController) openPluginUnixFS(
	ctx context.Context,
	unixfsID string,
	matchedPrefix string,
	manifestRoot string,
	released func(),
) (*unixfs.FSHandle, func(), error) {
	// Parse the base58 manifest root hash into a content-addressed BlockRef.
	var rootHash hash.Hash
	if err := rootHash.ParseFromB58(manifestRoot); err != nil {
		return nil, nil, errors.Wrapf(err, "parse manifest root %s", manifestRoot)
	}
	manifestRef := &block.BlockRef{Hash: &rootHash}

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

	// Try the cached Space first for instant hit on repeated asset requests.
	c.spaceCacheMtx.RLock()
	cachedSpaceID := c.spaceCache[unixfsID]
	c.spaceCacheMtx.RUnlock()
	if cachedSpaceID != "" {
		if fsHandle, cleanup, err := c.openFromSpace(
			ctx, ctx, dClient, sess, cachedSpaceID, matchedPrefix, manifestRef, released,
		); err == nil {
			return fsHandle, cleanup, nil
		}
	}

	// Probe all Spaces concurrently so the Space holding manifestRef wins immediately.
	type probeResult struct {
		spaceID string
		handle  *unixfs.FSHandle
		cleanup func()
		err     error
	}
	probeCtx, cancelProbes := context.WithCancel(ctx)
	defer cancelProbes()
	results := make(chan probeResult, len(spaces))
	launched := 0
	for _, sp := range spaces {
		spaceID := sp.GetEntry().GetRef().GetProviderResourceRef().GetId()
		if spaceID == "" || spaceID == cachedSpaceID {
			continue
		}
		launched++
		go func(sid string) {
			// Probe one Space under probeCtx while binding any winning FSHandle to ctx.
			h, cl, probeErr := c.openFromSpace(
				probeCtx, ctx, dClient, sess, sid, matchedPrefix, manifestRef, released,
			)
			results <- probeResult{spaceID: sid, handle: h, cleanup: cl, err: probeErr}
		}(spaceID)
	}

	// Take the first successful Space and cancel remaining probes immediately.
	var lastErr error
	for range launched {
		res := <-results
		if res.err == nil && res.handle != nil {
			cancelProbes()
			c.spaceCacheMtx.Lock()
			c.spaceCache[unixfsID] = res.spaceID
			c.spaceCacheMtx.Unlock()
			return res.handle, res.cleanup, nil
		}
		if res.err != nil {
			lastErr = res.err
		}
	}

	// Clean up daemon resources when no Space held the requested manifest root.
	sess.Release()
	dClient.Close()
	if lastErr != nil {
		return nil, nil, errors.Wrapf(lastErr, "manifest %s not found in daemon spaces", unixfsID)
	}
	return nil, nil, errors.Errorf("manifest %s not found in daemon spaces", unixfsID)
}

// openFromSpace reads manifestRef from spaceID's World block store and opens its UnixFS tree.
func (c *PluginAssetsController) openFromSpace(
	probeCtx context.Context,
	handleCtx context.Context,
	dClient *daemon.Client,
	sess *s4wave_session.Session,
	spaceID string,
	matchedPrefix string,
	manifestRef *block.BlockRef,
	released func(),
) (*unixfs.FSHandle, func(), error) {
	// Mount the Space and open a storage cursor over its World block store.
	spaceSvc, relSpace, err := s4wave_mount.Space(probeCtx, dClient.Resources(), sess, spaceID)
	if err != nil {
		return nil, nil, err
	}
	engine, err := s4wave_mount.WorldEngine(probeCtx, dClient.Resources(), spaceSvc)
	if err != nil {
		relSpace()
		return nil, nil, err
	}
	bls, err := engine.BuildStorageCursor(handleCtx)
	if err != nil {
		engine.Release()
		relSpace()
		return nil, nil, err
	}

	// Decode the pinned Manifest block directly from the Space's block store.
	bls.SetRootRef(manifestRef)
	_, bcs := bls.BuildTransaction(nil)
	m, err := bldr_manifest.UnmarshalManifest(probeCtx, bcs)
	if err != nil {
		bls.Release()
		engine.Release()
		relSpace()
		return nil, nil, err
	}

	// Select the assets or dist UnixFS root from the decoded Manifest.
	fsRef := m.GetAssetsFsRef()
	if matchedPrefix == bldr_plugin.PluginDistFsIdPrefix {
		fsRef = m.GetDistFsRef()
	}
	if fsRef == nil {
		bls.Release()
		engine.Release()
		relSpace()
		return nil, nil, errors.Errorf("manifest %s has empty filesystem ref", m.GetMeta().GetManifestId())
	}

	// Open the content-addressed UnixFS tree over the Space's storage cursor.
	bls.SetRootRef(fsRef)
	ufs := unixfs_block_fs.NewWritableFS(handleCtx, unixfs_block.NodeType_NodeType_DIRECTORY, bls)
	fsHandle, err := unixfs.NewFSHandle(ufs)
	if err != nil {
		ufs.Release()
		bls.Release()
		engine.Release()
		relSpace()
		return nil, nil, err
	}
	if released != nil {
		fsHandle.AddReleaseCallback(released)
	}
	cleanup := func() {
		// Release the UnixFS handle, block cursor, Space, and daemon client cleanly.
		fsHandle.Release()
		ufs.Release()
		bls.Release()
		engine.Release()
		relSpace()
		sess.Release()
		dClient.Close()
	}
	return fsHandle, cleanup, nil
}

// _ is a type assertion.
var _ controller.Controller = (*PluginAssetsController)(nil)
var _ directive.Resolver = (*pluginAssetsResolver)(nil)
