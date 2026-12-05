package plugin_host

import (
	"context"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/promise"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_rpc_server "github.com/s4wave/spacewave/db/unixfs/rpc/server"
)

// pluginHostServerFsTracker tracks a plugin fs for ongoing rpc calls for the plugin host server.
type pluginHostServerFsTracker struct {
	// s owns the bus and tracker lifetime.
	s *PluginHostServer
	// pluginID selects the family and optional immutable manifest.
	pluginID string
	// resultPromiseCtr publishes available services or their load failure.
	resultPromiseCtr *promise.PromiseContainer[*pluginHostServerFsTrackerResult]
}

// pluginHostServerFsTrackerResult exposes filesystem services for one retained execution.
type pluginHostServerFsTrackerResult struct {
	// assetsMux serves immutable plugin assets.
	assetsMux srpc.Mux
	// distMux serves immutable plugin distribution files.
	distMux srpc.Mux
}

// newPluginHostServerFsTracker constructs a new plugin host server fs tracker.
func (s *PluginHostServer) newPluginHostServerFsTracker(pluginID string) (keyed.Routine, *pluginHostServerFsTracker) {
	tr := &pluginHostServerFsTracker{
		s:                s,
		pluginID:         pluginID,
		resultPromiseCtr: promise.NewPromiseContainer[*pluginHostServerFsTrackerResult](),
	}
	return tr.execute, tr
}

// execute retains the demanded plugin and filesystem services until release or load failure.
func (t *pluginHostServerFsTracker) execute(rctx context.Context) (rerr error) {
	// The keyed tracker owns retry. Publish each terminal load failure to
	// waiters.
	t.resultPromiseCtr.SetPromise(nil)
	defer func() {
		if rerr != nil && rctx.Err() == nil {
			t.resultPromiseCtr.SetResult(nil, rerr)
		}
	}()

	// Derive a cancellable context for this execution.
	ctx, ctxCancel := context.WithCancelCause(rctx)
	defer ctxCancel(context.Canceled)

	// Parse the plugin artifact id and detect self-hosted plugins.
	pluginID := t.pluginID
	familyID, manifestRoot, err := bldr_plugin.ParsePluginArtifactID(pluginID, false)
	if err != nil {
		return err
	}
	selfRoot := t.s.manifestSnapshot.GetManifestRef().GetRootRef().GetHash().MarshalString()
	self := familyID == t.s.pluginID && (manifestRoot == "" || manifestRoot == selfRoot)
	if !self {
		release, err := t.retainPlugin(ctx, ctxCancel, familyID, manifestRoot)
		if err != nil {
			return err
		}
		defer release()
	}

	// Resolve filesystem providers without waiting for backend registration.
	assetsUnixFSID := bldr_plugin.PluginAssetsFsId(pluginID)
	distUnixFSID := bldr_plugin.PluginDistFsId(pluginID)
	assetsAccessFunc := t.accessFiles(ctx, assetsUnixFSID)
	distAccessFunc := t.accessFiles(ctx, distUnixFSID)

	// Retain cursors and their RPC services for this execution.
	assetsFsCursor := unixfs_access.NewFSCursor(assetsAccessFunc)
	defer assetsFsCursor.Release()
	distFsCursor := unixfs_access.NewFSCursor(distAccessFunc)
	defer distFsCursor.Release()

	// Build the muxes and cursor services for both filesystems.
	assetsMux, distMux := srpc.NewMux(nil), srpc.NewMux(nil)
	assetsFsCursorServiceServer := unixfs_rpc_server.NewFSCursorService(assetsFsCursor)
	defer assetsFsCursorServiceServer.Release(true)
	distFsCursorServiceServer := unixfs_rpc_server.NewFSCursorService(distFsCursor)
	defer distFsCursorServiceServer.Release(true)

	// Publish services only after both cursors have cleanup registered.
	_ = unixfs_rpc.SRPCRegisterFSCursorService(assetsMux, assetsFsCursorServiceServer)
	_ = unixfs_rpc.SRPCRegisterFSCursorService(distMux, distFsCursorServiceServer)

	// Publish the filesystem services to waiters.
	t.resultPromiseCtr.SetResult(&pluginHostServerFsTrackerResult{
		assetsMux: assetsMux,
		distMux:   distMux,
	}, nil)

	// A terminal load failure cancels active reads before retrying the tracker.
	<-ctx.Done()

	return context.Cause(ctx)
}

// retainPlugin retains the execution that serves the plugin files and returns
// its release. A current execution publishes its files under the artifact ID
// of its manifest root, and the scheduler mounts that root's files for as long
// as they are accessed, so a request for that root retains those files instead
// of starting a second execution of the same manifest. Otherwise it loads the
// plugin at the manifest without waiting for startup: a worker needs these
// files before it can connect and report capability-registration completion.
//
// The caller's access is decided first, before any lookup: the files lookup
// reaches resolvers that mount the root they name.
//
// Losing the retained files or a terminal load failure cancels the execution.
func (t *pluginHostServerFsTracker) retainPlugin(
	ctx context.Context,
	cancel context.CancelCauseFunc,
	familyID, manifestRoot string,
) (func(), error) {
	// Bind the load to the caller's instance key, refusing a read of a pinned
	// build the caller may not read.
	sel := selectsNoBuild
	if manifestRoot != "" {
		sel = readsBuildFiles
	}
	instanceKey, err := t.s.loadInstanceKey(familyID, "", sel)
	if err != nil {
		return nil, err
	}

	// Retain the files a current execution already publishes for the root.
	if manifestRoot != "" {
		_, filesRef, err := unixfs_access.ExAccessUnixFS(
			ctx,
			t.s.b,
			bldr_plugin.PluginAssetsFsId(t.pluginID),
			true,
			func() { cancel(errors.New("published plugin files were released")) },
		)
		if err != nil {
			return nil, err
		}
		if filesRef != nil {
			return filesRef.Release, nil
		}
	}

	// Mount a pinned manifest's assets without executing the plugin, or load
	// the active plugin when no manifest root is pinned.
	loadDir := bldr_plugin.NewLoadPluginAtManifest(familyID, instanceKey, "")
	if manifestRoot != "" {
		loadDir = bldr_plugin.NewLoadPluginAssetsAtManifest(familyID, instanceKey, manifestRoot)
	}
	var running atomic.Int32
	load, pluginRef, err := t.s.b.AddDirective(
		ctx,
		loadDir,
		directive.NewCallbackHandler(
			func(directive.AttachedValue) { running.Add(1) },
			func(directive.AttachedValue) { running.Add(-1) },
			func() { cancel(errors.New("plugin file provider was released")) },
		),
	)
	if err != nil {
		return nil, err
	}

	// Fail once the load idles with no running instance.
	removeIdle := load.AddIdleCallback(func(idle bool, errs []error) {
		if !idle || running.Load() != 0 {
			return
		}
		for _, err := range errs {
			if err != nil && !errors.Is(err, context.Canceled) {
				cancel(err)
				return
			}
		}
		cancel(errors.New("plugin executable is unavailable: " + t.pluginID))
	})
	return func() {
		removeIdle()
		pluginRef.Release()
	}, nil
}

// accessFiles binds filesystem acquisition to the tracked execution without waiting
// for registration. Worker startup can fetch its modules before it reports
// ready. Failed loading cancels a blocked read and invalidates acquired
// cursors.
//
// A caller that retries a released acquisition fails once the execution ended.
func (t *pluginHostServerFsTracker) accessFiles(lifetime context.Context, id string) unixfs_access.AccessUnixFSFunc {
	access := unixfs_access.NewAccessUnixFSViaBusFunc(t.s.b, id, false)
	return func(caller context.Context, released func()) (*unixfs.FSHandle, func(), error) {
		// Fail without retry once the tracked execution ended.
		if lifetime.Err() != nil {
			return nil, nil, context.Cause(lifetime)
		}

		// Bind the acquisition to the tracked execution lifetime.
		ctx, cancel := context.WithCancelCause(caller)
		stop := context.AfterFunc(lifetime, func() {
			cancel(context.Cause(lifetime))
			if released != nil {
				released()
			}
		})

		// Acquire the filesystem handle, reporting the tracked cause on failure.
		handle, release, err := access(ctx, released)
		if err != nil {
			stop()
			cause := context.Cause(ctx)
			cancel(context.Canceled)
			if cause != nil {
				err = cause
			}
			return nil, nil, err
		}

		// Release the handle and the lifetime binding together.
		return handle, func() {
			stop()
			cancel(context.Canceled)
			release()
		}, nil
	}
}
