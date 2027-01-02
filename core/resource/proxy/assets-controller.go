//go:build !js

package proxy

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/core/daemon"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_bucket_lookup "github.com/s4wave/spacewave/sdk/bucket/lookup"
	s4wave_mount "github.com/s4wave/spacewave/sdk/mount"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// PluginAssetsController resolves AccessUnixFS directives for Space plugins
// hosted by an external Spacewave daemon (such as glados-web) by reading their
// content-addressed Manifest and AssetsFsRef directly from the Space World's
// block store over the daemon's ResourceService.
type PluginAssetsController struct {
	// le logs plugin asset proxy resolution and failures.
	le *logrus.Entry
	// ctxMtx guards ctx written by Execute and read by openPluginUnixFS.
	ctxMtx sync.RWMutex
	// ctx is the controller lifetime context for long-lived FSHandle daemon clients.
	ctx context.Context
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

// Execute stores the controller lifetime context and runs until ctx is cancelled.
func (c *PluginAssetsController) Execute(ctx context.Context) error {
	// Record the active execution context before waiting for shutdown.
	c.ctxMtx.Lock()
	c.ctx = ctx
	c.ctxMtx.Unlock()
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
	if c.le != nil {
		c.le.WithFields(logrus.Fields{
			"unixfs-id":     unixfsID,
			"plugin-id":     pluginID,
			"manifest-root": manifestRoot,
		}).Info("resource/proxy/assets: resolving Space plugin filesystem")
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
) (retHandle *unixfs.FSHandle, retCleanup func(), retErr error) {
	// Log the exact outcome of opening the daemon-backed Space plugin filesystem.
	defer func() {
		if c.le == nil {
			return
		}
		if retErr != nil {
			c.le.WithError(retErr).WithField("unixfs-id", unixfsID).Warn("resource/proxy/assets: openPluginUnixFS failed")
		} else {
			c.le.WithField("unixfs-id", unixfsID).Info("resource/proxy/assets: openPluginUnixFS succeeded")
		}
	}()

	// Bind long-lived daemon client, cursor, and UnixFS handles to controller lifetime
	// (cancelled in cleanup) so a short-lived caller RPC context cannot tear them down.
	c.ctxMtx.RLock()
	baseCtx := c.ctx
	c.ctxMtx.RUnlock()
	if baseCtx == nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	handleCtx, cancelHandle := context.WithCancel(baseCtx)
	defer func() {
		if retErr != nil {
			cancelHandle()
		}
	}()

	// Connect to the daemon and find the active Session via ListSessions.
	conn, err := c.target.Dial(ctx)
	if err != nil {
		cancelHandle()
		return nil, nil, errors.Wrapf(err, "dial daemon %s for %s", c.target.Raw, unixfsID)
	}
	dClient, err := daemon.NewClient(handleCtx, conn)
	if err != nil {
		_ = conn.Close()
		cancelHandle()
		return nil, nil, errors.Wrapf(err, "init daemon client for %s", unixfsID)
	}
	sessionEntries, err := dClient.Root().ListSessions(ctx)
	if err != nil || len(sessionEntries) == 0 {
		dClient.Close()
		cancelHandle()
		if err != nil {
			return nil, nil, errors.Wrapf(err, "list daemon sessions for %s", unixfsID)
		}
		return nil, nil, errors.Errorf("no active daemon sessions for %s", unixfsID)
	}

	// Mount the first active Session and enumerate its Spaces.
	sessResID, err := dClient.Root().MountSession(ctx, sessionEntries[0].GetSessionRef())
	if err != nil {
		dClient.Close()
		cancelHandle()
		return nil, nil, errors.Wrapf(err, "mount daemon session for %s", unixfsID)
	}
	sessRef := dClient.Resources().CreateResourceReference(sessResID)
	sess, err := s4wave_session.NewSession(dClient.Resources(), sessRef)
	if err != nil {
		sessRef.Release()
		dClient.Close()
		cancelHandle()
		return nil, nil, errors.Wrapf(err, "open daemon session for %s", unixfsID)
	}
	spaces, err := s4wave_mount.ListSpaces(ctx, sess)
	if err != nil {
		sess.Release()
		dClient.Close()
		cancelHandle()
		return nil, nil, errors.Wrapf(err, "list daemon spaces for %s", unixfsID)
	}

	// Try the cached Space first for instant hit on repeated asset requests.
	wrapCleanup := func(spaceCleanup func()) func() {
		return func() {
			if spaceCleanup != nil {
				spaceCleanup()
			}
			sess.Release()
			dClient.Close()
			cancelHandle()
		}
	}
	c.spaceCacheMtx.RLock()
	cachedSpaceID := c.spaceCache[unixfsID]
	c.spaceCacheMtx.RUnlock()
	if cachedSpaceID != "" {
		if fsHandle, spaceCleanup, err := c.openFromSpace(
			ctx, handleCtx, dClient, sess, cachedSpaceID, matchedPrefix, manifestRoot,
		); err == nil {
			if released != nil {
				fsHandle.AddReleaseCallback(released)
			}
			return fsHandle, wrapCleanup(spaceCleanup), nil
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
			// Probe one Space under probeCtx while binding any winning FSHandle to handleCtx.
			h, cl, probeErr := c.openFromSpace(
				probeCtx, handleCtx, dClient, sess, sid, matchedPrefix, manifestRoot,
			)
			results <- probeResult{spaceID: sid, handle: h, cleanup: cl, err: probeErr}
		}(spaceID)
	}

	// Take the first successful Space, cancel remaining probes, and drain any
	// secondary matches so their per-Space handles are released cleanly.
	var winner *probeResult
	var lastErr error
	for range launched {
		res := <-results
		if res.err == nil && res.handle != nil {
			if winner == nil {
				r := res
				winner = &r
				cancelProbes()
				continue
			}
			if res.cleanup != nil {
				res.cleanup()
			}
			continue
		}
		if res.err != nil {
			lastErr = res.err
		}
	}
	if winner != nil {
		c.spaceCacheMtx.Lock()
		c.spaceCache[unixfsID] = winner.spaceID
		c.spaceCacheMtx.Unlock()
		if released != nil {
			winner.handle.AddReleaseCallback(released)
		}
		return winner.handle, wrapCleanup(winner.cleanup), nil
	}

	// Clean up daemon resources when no Space held the requested manifest root.
	sess.Release()
	dClient.Close()
	cancelHandle()
	if c.le != nil {
		c.le.WithError(lastErr).WithField("unixfs-id", unixfsID).Warn("resource/proxy/assets: failed to open Space plugin filesystem")
	}
	if lastErr != nil {
		return nil, nil, errors.Wrapf(lastErr, "manifest %s not found in daemon spaces", unixfsID)
	}
	return nil, nil, errors.Errorf("manifest %s not found in daemon spaces", unixfsID)
}

// openFromSpace reads manifestRoot from spaceID's World and opens its UnixFS tree.
func (c *PluginAssetsController) openFromSpace(
	probeCtx context.Context,
	handleCtx context.Context,
	dClient *daemon.Client,
	sess *s4wave_session.Session,
	spaceID string,
	matchedPrefix string,
	manifestRoot string,
) (*unixfs.FSHandle, func(), error) {
	// Mount the Space and look up the manifest ObjectRef (carrying TransformConf).
	spaceSvc, relSpace, err := s4wave_mount.Space(probeCtx, dClient.Resources(), sess, spaceID)
	if err != nil {
		return nil, nil, err
	}
	engine, err := s4wave_mount.WorldEngine(probeCtx, dClient.Resources(), spaceSvc)
	if err != nil {
		relSpace()
		return nil, nil, err
	}

	// List manifest stores in this Space and gather their manifest ObjectRefs.
	tx, err := engine.NewTransaction(probeCtx, false)
	if err != nil {
		engine.Release()
		relSpace()
		return nil, nil, err
	}
	storeKeys, err := world_types.ListObjectsWithType(probeCtx, tx, bldr_manifest_world.ManifestStoreTypeID)
	if err != nil {
		tx.Discard()
		engine.Release()
		relSpace()
		return nil, nil, err
	}

	// Collect all manifest keys and their root ObjectRefs from the Space stores.
	manifestKeys, err := bldr_manifest_world.ListManifests(probeCtx, tx, storeKeys...)
	if err != nil {
		tx.Discard()
		engine.Release()
		relSpace()
		return nil, nil, err
	}
	roots, err := world.GetObjectRootRefsBatch(probeCtx, tx, manifestKeys)
	tx.Discard()
	if err != nil {
		engine.Release()
		relSpace()
		return nil, nil, err
	}

	// Match the manifest ObjectRef whose root hash equals manifestRoot.
	var rootRef *bucket.ObjectRef
	for _, r := range roots {
		if ref := r.RootRef; ref != nil && ref.GetRootRef().GetHash().MarshalString() == manifestRoot {
			rootRef = ref
			break
		}
	}
	if rootRef == nil {
		engine.Release()
		relSpace()
		return nil, nil, errors.Errorf("manifest root %s not found in space %s", manifestRoot, spaceID)
	}

	// Ask the daemon's World engine to open a cursor on rootRef with its TransformConf applied.
	engClient, err := engine.GetResourceRef().GetClient()
	if err != nil {
		engine.Release()
		relSpace()
		return nil, nil, err
	}
	engSvc := s4wave_world.NewSRPCEngineResourceServiceClient(engClient)
	wsResp, err := engSvc.AccessWorldState(probeCtx, &s4wave_world.AccessWorldStateRequest{Ref: rootRef})
	if err != nil {
		engine.Release()
		relSpace()
		return nil, nil, err
	}
	cursorRef := dClient.Resources().CreateResourceReference(wsResp.GetResourceId())
	manifestCursor, err := s4wave_bucket_lookup.NewCursor(handleCtx, cursorRef)
	if err != nil {
		cursorRef.Release()
		engine.Release()
		relSpace()
		return nil, nil, err
	}

	// Unmarshal the Manifest from the daemon-transformed storage cursor.
	_, bcs := manifestCursor.BuildTransaction(nil)
	m, err := bldr_manifest.UnmarshalManifest(probeCtx, bcs)
	if err != nil {
		manifestCursor.Release()
		engine.Release()
		relSpace()
		return nil, nil, err
	}

	// Select the assets or dist UnixFS root from the decoded Manifest.
	var fsRef *block.BlockRef
	if matchedPrefix == bldr_plugin.PluginDistFsIdPrefix {
		fsRef = m.GetDistFsRef()
	} else {
		fsRef = m.GetAssetsFsRef()
	}
	if fsRef == nil {
		manifestCursor.Release()
		engine.Release()
		relSpace()
		return nil, nil, errors.Errorf("manifest %s has empty filesystem ref", m.GetMeta().GetManifestId())
	}

	// Open the content-addressed UnixFS tree over the daemon-backed manifest cursor.
	manifestCursor.SetRootRef(fsRef)
	ufs := unixfs_block_fs.NewWritableFS(handleCtx, unixfs_block.NodeType_NodeType_DIRECTORY, manifestCursor)
	fsHandle, err := unixfs.NewFSHandle(ufs)
	if err != nil {
		ufs.Release()
		manifestCursor.Release()
		engine.Release()
		relSpace()
		return nil, nil, err
	}
	cleanup := func() {
		// Release only the per-Space UnixFS handle, block cursor, engine, and Space.
		fsHandle.Release()
		ufs.Release()
		manifestCursor.Release()
		engine.Release()
		relSpace()
	}
	return fsHandle, cleanup, nil
}

// _ is a type assertion.
var _ controller.Controller = (*PluginAssetsController)(nil)
var _ directive.Resolver = (*pluginAssetsResolver)(nil)
