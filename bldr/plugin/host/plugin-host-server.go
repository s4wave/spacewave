package plugin_host

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	controller_exec "github.com/aperturerobotics/controllerbus/controller/exec"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	bldr_frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	storage_volume "github.com/s4wave/spacewave/bldr/storage/volume"
	"github.com/s4wave/spacewave/db/volume"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// PluginHostServer implements the PluginHost rpc service.
type PluginHostServer struct {
	// b is the bus.
	b bus.Bus
	// le is the logger.
	le *logrus.Entry
	// pluginID is the plugin id.
	pluginID string
	// instanceKey is the plugin instance key.
	instanceKey string
	// manifestSnapshot is the plugin manifestSnapshot snapshot.
	manifestSnapshot *bldr_manifest.ManifestSnapshot
	// historical suppresses current-generation registration in an immutable replay worker.
	historical bool
	// prepared delays publication until the scheduler admits this candidate.
	prepared bool
	// namesPeers permits LoadPlugin requests that select the peer whose
	// approvals decide their roots.
	namesPeers bool
	// registrationInstanceKey identifies the logical installation, independent of RPC routing.
	registrationInstanceKey string
	// hostVolumeInfo is the host volume information.
	hostVolumeInfo *volume.VolumeInfo
	// hostStorageID is the Storage ID on the host bus that this plugin
	// instance allocates named volumes through. Empty selects the host
	// default storage.
	hostStorageID string
	// hostExportPluginIDs are the scheduler's trusted plugins: they may
	// select any instance, and the others reach them on the scheduler's
	// key.
	hostExportPluginIDs []string
	// scheduler is the host scheduler running this plugin, if any.
	scheduler bldr_plugin.PluginScheduler
	// pluginFsTracker tracks loaded plugin FSCursor servers.
	// TODO: pluginFsTracker needs a KeyedRefCountValue type that resolves a
	// value with the same logic as refcount/refcount.go.
	// TODO: KeyedRefCountValue would be a lot simpler and less prone to
	// errors here.
	pluginFsTracker *keyed.KeyedRefCount[string, *pluginHostServerFsTracker]
}

// NewPluginHostServer constructs a PluginHostServer whose file servers use ctx.
func NewPluginHostServer(
	ctx context.Context,
	b bus.Bus,
	le *logrus.Entry,
	conf PluginHostServerConfig,
) *PluginHostServer {
	// Install the plugin identity and host policy before starting the tracker.
	s := &PluginHostServer{
		b:                       b,
		le:                      le,
		pluginID:                conf.PluginID,
		instanceKey:             conf.InstanceKey,
		registrationInstanceKey: conf.RegistrationInstanceKey,
		manifestSnapshot:        conf.ManifestSnapshot,
		hostVolumeInfo:          conf.HostVolumeInfo,
		hostStorageID:           conf.HostStorageID,
		historical:              conf.Historical,
		prepared:                conf.Prepared,
		namesPeers:              conf.NamesPeers,
		hostExportPluginIDs:     conf.HostExportPluginIDs,
		scheduler:               conf.Scheduler,
	}

	// Tie the file server tracker to the plugin host's context.
	s.pluginFsTracker = keyed.NewKeyedRefCountWithLogger(
		s.newPluginHostServerFsTracker,
		le,
		keyed.WithRetry[string, *pluginHostServerFsTracker](&backoff.Backoff{}),
	)
	s.pluginFsTracker.SetContext(ctx, true)
	return s
}

// GetPluginInfo returns information about the running plugin.
func (s *PluginHostServer) GetPluginInfo(
	ctx context.Context,
	req *bldr_plugin.GetPluginInfoRequest,
) (*bldr_plugin.GetPluginInfoResponse, error) {
	return &bldr_plugin.GetPluginInfoResponse{
		PluginId: s.pluginID,
		ManifestRef: bldr_manifest.NewManifestRef(
			s.manifestSnapshot.GetManifest().GetMeta().CloneVT(),
			s.manifestSnapshot.GetManifestRef().Clone(),
		),
		HostVolumeInfo: s.hostVolumeInfo,
		HostStorageId:  s.hostStorageID,
		Historical:     s.historical,
		Prepared:       s.prepared,
		InstanceKey:    s.registrationInstanceKey,
	}, nil
}

// LoadPlugin requests to send a LoadPlugin directive.
func (s *PluginHostServer) LoadPlugin(
	req *bldr_plugin.LoadPluginRequest,
	strm bldr_plugin.SRPCPluginHost_LoadPluginStream,
) error {
	// Validate the request.
	if err := req.Validate(); err != nil {
		return err
	}
	if err := s.refuseLoad(req); err != nil {
		return err
	}

	// Resolve the instance key the caller may load into the request.
	pluginID := req.GetPluginId()
	sel := selectsNoBuild
	if len(req.GetManifests()) != 0 || req.GetManifestRoot() != "" {
		sel = runsBuild
	}
	instanceKey, err := s.loadInstanceKey(pluginID, req.GetInstanceKey(), sel)
	if err != nil {
		return err
	}
	if instanceKey != req.GetInstanceKey() {
		req = req.CloneVT()
		req.InstanceKey = instanceKey
	}

	// Handle the load request through the bus.
	s.le.Debugf("plugin %q is loading plugin %q via rpc request", s.pluginID, pluginID)
	return HandleLoadPluginRpc(s.b, req, strm)
}

// refuseLoad returns why this server's plugin may not send req, or nil. The
// function enforces every rule about what a request may select beyond the
// caller's own scope: a peer whose approvals decide the roots is selected only
// by a plugin granted NamesPeers.
func (s *PluginHostServer) refuseLoad(req *bldr_plugin.LoadPluginRequest) error {
	if req.GetPeerId() != "" && !s.namesPeers {
		return errors.Errorf("plugin %q may not name the approving peer of a load", s.pluginID)
	}
	return nil
}

// buildSelection is what a load selects of the target plugin's builds.
type buildSelection int

const (
	// selectsNoBuild runs the build the host selects.
	selectsNoBuild buildSelection = iota
	// readsBuildFiles reads the files of an exact build without running it.
	readsBuildFiles
	// runsBuild runs an exact build, by manifests or a manifest root.
	runsBuild
)

// loadInstanceKey returns the instance key a load of pluginID by this server's
// plugin runs under, given the key the request selects, which may be empty,
// and what the load selects of pluginID's builds.
//
// Invariant: a plugin cannot obtain an instance, of itself or of another
// plugin, on a wider volume view than its own. The rules:
//
//   - A host-export caller may select any key. An empty key selects the
//     scheduler's key.
//   - Any other load inherits the caller's own binding key: an empty key or
//     the caller's own key selects that binding key, and any other key is
//     refused.
//
// A load of a host-export plugin under any key runs the scheduler's own
// instance of that plugin. The scheduler makes that decision for every source
// of loads.
//
// Invariant: only the host's own start path pins a build of a host-export
// plugin. A load that runs an exact build of a host-export plugin is refused
// whatever the key and whoever asks, so no plugin starts a second build of
// one with the host's powers on this volume.
//
// Invariant: only a host-export plugin reads the files of an exact build of
// a host-export plugin. Mounting those files registers the build's web
// packages on the host bus, so any other plugin is refused before any lookup
// or mount of them.
func (s *PluginHostServer) loadInstanceKey(pluginID, instanceKey string, sel buildSelection) (string, error) {
	hostTarget := sel != selectsNoBuild && slices.Contains(s.hostExportPluginIDs, pluginID)
	switch {
	case hostTarget && (sel == runsBuild || !s.callerIsHostPlugin()):
		return "", errors.Errorf("plugin %s may not select a build of host plugin %s", s.pluginID, pluginID)
	case s.callerIsHostPlugin():
		if instanceKey == "" {
			return s.instanceKey, nil
		}
		return instanceKey, nil
	case instanceKey == "" || instanceKey == s.registrationInstanceKey:
		return s.registrationInstanceKey, nil
	}
	return "", errors.Errorf("plugin %s may not load %s at instance %q", s.pluginID, pluginID, instanceKey)
}

// PluginRpc forwards an RPC call to a remote plugin.
// The plugin will remain loaded as long as the RPC is active.
// Component ID: plugin id, or plugin id / instance key for instanced plugins.
func (s *PluginHostServer) PluginRpc(strm bldr_plugin.SRPCPluginHost_PluginRpcStream) error {
	return bldr_plugin.ProxyPluginRpc(
		strm,
		func(ctx context.Context, componentID string) (rpcstream.RpcStreamCaller[bldr_plugin.SRPCPlugin_PluginRpcClient], string, func(), error) {
			// Parse the component id.
			pluginID, instanceKey, manifestRoot, err := bldr_plugin.ParsePluginRpcComponentID(componentID)
			if err != nil {
				return nil, "", nil, err
			}

			// Open the target's PluginRpc stamped with this plugin's identity.
			caller, release, err := s.openPluginRpc(ctx, pluginID, instanceKey, manifestRoot)
			if err != nil {
				return nil, "", nil, err
			}
			return caller, s.caller().ComponentID(), release, nil
		},
	)
}

// openPluginRpc loads pluginID at the instance this server's plugin may reach
// and returns the target's PluginRpc caller and a release function. The caller
// opens the stream with this server's PluginCaller as the component ID, so the
// target serves the call under "plugin/<caller>" and never on its root mux.
func (s *PluginHostServer) openPluginRpc(
	ctx context.Context,
	pluginID, instanceKey, manifestRoot string,
) (rpcstream.RpcStreamCaller[bldr_plugin.SRPCPlugin_PluginRpcClient], func(), error) {
	// Reject an empty target and self-calls.
	if pluginID == "" {
		return nil, nil, bldr_plugin.ErrEmptyPluginID
	}
	if pluginID == s.pluginID && instanceKey == "" {
		return nil, nil, errors.Errorf("plugin cannot send rpc to itself: %s", pluginID)
	}

	// Build the load directive for the target plugin.
	sel := selectsNoBuild
	if manifestRoot != "" {
		sel = runsBuild
	}
	instanceKey, err := s.loadInstanceKey(pluginID, instanceKey, sel)
	if err != nil {
		return nil, nil, err
	}
	dir := bldr_plugin.NewLoadPluginInstanced(pluginID, instanceKey)
	if manifestRoot != "" {
		dir = bldr_plugin.NewLoadPluginAtManifest(pluginID, instanceKey, manifestRoot)
	}

	// Wait for the plugin to run and return its PluginRpc caller.
	running, _, clientRef, err := bus.ExecWaitValue[bldr_plugin.RunningPlugin](
		ctx, s.b, dir, bus.ReturnIfIdle(manifestRoot != ""), nil, nil,
	)
	if err != nil {
		return nil, nil, err
	}
	if running == nil {
		return nil, nil, errors.Errorf("plugin %s: exact manifest %s is unavailable", pluginID, manifestRoot)
	}
	srv := bldr_plugin.NewSRPCPluginClient(running.GetRpcClient())
	return srv.PluginRpc, clientRef.Release, nil
}

// PluginFsRpc accesses a FSCursorService to access the plugin assets or dist filesystems.
// The plugin will remain loaded as long as the RPC is active.
// Component ID: plugin-assets or plugin-dist.
func (s *PluginHostServer) PluginFsRpc(rpcStream bldr_plugin.SRPCPluginHost_PluginFsRpcStream) error {
	return rpcstream.HandleRpcStream(
		rpcStream,
		func(
			ctx context.Context,
			unixfsID string,
			released func(),
		) (srpc.Invoker, func(), error) {
			// The component id must identify a filesystem.
			if unixfsID == "" {
				return nil, nil, errors.New("component id must be set to filesystem id")
			}

			// Validate the unixfs id and resolve the owning plugin.
			pluginID, matchedPrefix, err := bldr_plugin.ValidatePluginUnixfsID(unixfsID, true)
			if err != nil {
				return nil, nil, err
			}

			// Self-access retains this execution's files after a newer revision loads.
			if pluginID == "" || pluginID == s.pluginID {
				pluginID = bldr_plugin.PluginArtifactID(s.pluginID, s.manifestSnapshot.GetManifestRef().GetRootRef().GetHash().MarshalString())
			}

			// Wait for the plugin reference to be ready.
			pluginRef, data, _ := s.pluginFsTracker.AddKeyRef(pluginID)

			// Await the filesystem services for the plugin.
			res, err := data.resultPromiseCtr.Await(ctx)
			if err != nil {
				pluginRef.Release()
				return nil, nil, err
			}

			// Select the mux for the requested filesystem prefix.
			var mux srpc.Mux
			switch matchedPrefix {
			case bldr_plugin.PluginDistFsIdPrefix:
				mux = res.distMux
			case bldr_plugin.PluginAssetsFsIdPrefix:
				mux = res.assetsMux
			default:
				pluginRef.Release()
				return nil, nil, errors.Errorf("unexpected unixfs id prefix: %v", matchedPrefix)
			}

			// Return the release function.
			return mux, pluginRef.Release, nil
		},
	)
}

// HostBusInvoker returns the invoker for the calls the plugin makes to
// services its mux does not register. allowedServiceIDs are host bus service
// IDs a plugin outside the host set may also call, matched exactly.
//
// Invariant: a plugin outside the host's set can call only the services the
// host registered for it and other plugins' services under its own binding
// key. No other service on the host bus is reachable from that plugin.
func (s *PluginHostServer) HostBusInvoker(allowedServiceIDs []string) srpc.Invoker {
	serverID := bldr_plugin.PluginServerID(s.pluginID, "")
	return srpc.InvokerFunc(func(serviceID, methodID string, strm srpc.Stream) (bool, error) {
		// A host plugin reaches the whole bus. Retained frontend grants and
		// frontend dev-server probes may not be registered (e.g., in release
		// builds or after release), so those calls skip waiting for the service.
		if s.callerIsHostPlugin() {
			wait := !strings.HasPrefix(serviceID, bldr_frontend.AttachedServicePrefix) &&
				serviceID != bldr_frontend.SRPCFrontendServiceID &&
				!strings.HasSuffix(serviceID, "/"+bldr_frontend.SRPCFrontendServiceID)
			return bifrost_rpc.NewInvoker(s.b, serverID, wait).InvokeMethod(serviceID, methodID, strm)
		}

		// Any other plugin reaches the services allowed by exact ID.
		if slices.Contains(allowedServiceIDs, serviceID) {
			return bifrost_rpc.NewInvoker(s.b, serverID, true).InvokeMethod(serviceID, methodID, strm)
		}

		// Beyond those it reaches only other plugins' services.
		pluginID, remoteServiceID, ok := bldr_plugin.ParsePluginServiceID(serviceID)
		if !ok {
			s.le.Debugf("refused host bus service %q to plugin %q", serviceID, s.pluginID)
			return false, nil
		}

		// Deliver the call through the target's PluginRpc, as PluginRpc
		// does, so it arrives under "plugin/<caller>".
		caller, release, err := s.openPluginRpc(strm.Context(), pluginID, "", "")
		if err != nil {
			return true, err
		}
		defer release()
		client := rpcstream.NewRpcStreamClient(caller, s.caller().ComponentID(), false)
		return srpc.NewClientInvoker(client).InvokeMethod(remoteServiceID, methodID, strm)
	})
}

// caller returns the identity the host stamps on this server's plugin's calls
// to other plugins. It reads only fields set before the server is exposed.
func (s *PluginHostServer) caller() *bldr_plugin.PluginCaller {
	return &bldr_plugin.PluginCaller{
		PluginId:   s.pluginID,
		BindingKey: s.registrationInstanceKey,
		HostSet:    s.callerIsHostPlugin(),
	}
}

// callerIsHostPlugin reports whether this server's plugin is one the host
// itself starts: a member of the scheduler's host export list.
func (s *PluginHostServer) callerIsHostPlugin() bool {
	return slices.Contains(s.hostExportPluginIDs, s.pluginID)
}

// ExecController executes a config set on the host bus.
//
// Invariant: only plugins the host itself starts may run controllers on the
// host bus. A plugin loaded for a Space or approved by a person runs nothing
// there. Any other caller gets ErrNotHostPlugin before a config is resolved.
func (s *PluginHostServer) ExecController(
	req *controller_exec.ExecControllerRequest,
	strm bldr_plugin.SRPCPluginHost_ExecControllerStream,
) error {
	// Refuse a plugin the host did not start.
	if !s.callerIsHostPlugin() {
		s.le.Warnf("refused configset from plugin %q: %v", s.pluginID, bldr_plugin.ErrNotHostPlugin)
		return bldr_plugin.ErrNotHostPlugin
	}

	// Run the set on the host bus until the caller ends the stream.
	s.le.Debugf("plugin %q is applying a configset", s.pluginID)
	defer s.le.Debugf("plugin %q exited applying a configset", s.pluginID)
	return req.Execute(strm.Context(), s.b, true, strm.Send)
}

// closeVolumeTimeout bounds how long DeleteStorageVolume waits for the volume to
// close.
const closeVolumeTimeout = 30 * time.Second

// DeleteStorageVolume deletes a volume of a storage on the host bus.
//
// Invariants: only a plugin the host itself starts may delete a volume, as with
// ExecController, which already lets it write any of them. The host deletes no
// volume that a plugin has open: it waits until the volume leaves the bus, and
// fails with the volume kept when that takes longer than closeVolumeTimeout.
// The caller must let nothing open the volume again.
func (s *PluginHostServer) DeleteStorageVolume(
	ctx context.Context,
	req *bldr_plugin.DeleteStorageVolumeRequest,
) (*bldr_plugin.DeleteStorageVolumeResponse, error) {
	// Refuse a plugin the host did not start, and a request without a volume.
	if !s.callerIsHostPlugin() {
		s.le.Warnf("refused volume delete from plugin %q: %v", s.pluginID, bldr_plugin.ErrNotHostPlugin)
		return nil, bldr_plugin.ErrNotHostPlugin
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}

	// Wait until every plugin closed the volume.
	ctx, cancel := context.WithTimeout(ctx, closeVolumeTimeout)
	defer cancel()
	storageID, volumeID := bldr_plugin.ResolveHostStorageID(req.GetStorageId()), req.GetStorageVolumeId()
	if err := awaitVolumeClosed(ctx, s.b, bldr_plugin.HostStorageVolumeID(storageID, volumeID)); err != nil {
		return nil, errors.Wrap(err, "wait for the volume to close")
	}

	// Delete its backing store.
	err := storage_volume.DeleteVolume(ctx, s.b, &storage_volume.Config{
		StorageId:       storageID,
		StorageVolumeId: volumeID,
	})
	if err != nil {
		return nil, err
	}
	s.le.WithField("storage-volume-id", volumeID).Infof("plugin %q deleted a storage volume", s.pluginID)
	return &bldr_plugin.DeleteStorageVolumeResponse{}, nil
}

// awaitVolumeClosed waits until no controller on b serves the volume volumeID.
func awaitVolumeClosed(ctx context.Context, b bus.Bus, volumeID string) error {
	for {
		// Look for a controller that serves the volume.
		closed := make(chan struct{})
		vol, _, ref, err := bus.ExecWaitValue[volume.LookupVolumeValue](
			ctx,
			b,
			volume.NewLookupVolume(volumeID, ""),
			bus.ReturnIfIdle(true),
			sync.OnceFunc(func() { close(closed) }),
			nil,
		)
		if err != nil {
			return err
		}
		if vol == nil {
			if ref != nil {
				ref.Release()
			}
			return nil
		}

		// Wait for that controller to end, then look again.
		select {
		case <-closed:
			ref.Release()
		case <-ctx.Done():
			ref.Release()
			return context.Cause(ctx)
		}
	}
}

// WatchPluginStatus streams the host scheduler's plugin status.
func (s *PluginHostServer) WatchPluginStatus(
	req *bldr_plugin.WatchPluginStatusRequest,
	strm bldr_plugin.SRPCPluginHost_WatchPluginStatusStream,
) error {
	if s.scheduler == nil {
		return errors.New("plugin host has no scheduler")
	}
	instanceKey := s.scheduler.GetInstanceKey()
	return bldr_plugin.WatchPluginStatus(
		strm.Context(),
		nil,
		s.scheduler,
		func(status *bldr_plugin.PluginStatusSnapshot) error {
			return strm.Send(&bldr_plugin.WatchPluginStatusResponse{
				InstanceKey: instanceKey,
				Status:      status,
			})
		},
	)
}

// RestartPlugin restarts a plugin that was loaded for an instance.
//
// Invariant: only a plugin the host itself starts may end another plugin's
// execution, because such a plugin runs the Spaces that load the others. The
// caller is this server's plugin, never an ID from the request. No plugin may
// restart a host plugin, which every Space on the host shares.
func (s *PluginHostServer) RestartPlugin(
	ctx context.Context,
	req *bldr_plugin.RestartPluginRequest,
) (*bldr_plugin.RestartPluginResponse, error) {
	// Refuse a plugin the host did not start.
	if !s.callerIsHostPlugin() {
		return nil, bldr_plugin.ErrNotHostPlugin
	}

	// Require an instance's plugin.
	pluginID, instanceKey := req.GetPluginId(), req.GetInstanceKey()
	if err := bldr_plugin.ValidatePluginID(pluginID, false); err != nil {
		return nil, err
	}
	if instanceKey == "" {
		return nil, errors.New("instance_key is required")
	}
	if slices.Contains(s.hostExportPluginIDs, pluginID) {
		return nil, errors.Errorf("plugin %s may not restart host plugin %s", s.pluginID, pluginID)
	}
	if s.scheduler == nil {
		return nil, errors.New("plugin host has no scheduler")
	}

	// Restart the execution on the scheduler that runs the caller.
	loaded, err := s.scheduler.RestartPlugin(ctx, pluginID, instanceKey)
	if err != nil {
		return nil, err
	}
	s.le.Debugf("plugin %q restarted plugin %q at instance %q: loaded=%v", s.pluginID, pluginID, instanceKey, loaded)
	return &bldr_plugin.RestartPluginResponse{Loaded: loaded}, nil
}

// _ is a type assertion
var _ bldr_plugin.SRPCPluginHostServer = (*PluginHostServer)(nil)
