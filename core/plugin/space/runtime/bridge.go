package plugin_space_runtime

import (
	"slices"
	"strings"

	"github.com/aperturerobotics/controllerbus/directive"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host_root "github.com/s4wave/spacewave/bldr/plugin/host/root"
	plugin_space "github.com/s4wave/spacewave/core/plugin/space"
	"github.com/s4wave/spacewave/core/transport"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/media/track"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// bridgeFilter forwards generation lookups that conf's Space may resolve on the
// parent: its app plugin loads, its own World engine and operations, its plugin
// volumes, plugin host roots, root object type registrations and their
// metadata, and which Flowgraph node types its plugins supply.
func bridgeFilter(conf *plugin_space.Config, appPluginIDs []string) func(directive.Instance) (bool, error) {
	// Collect the volumes the Space plugin scheduler and process bindings open.
	volumeIDs := []string{bldr_plugin.PluginVolumeID}
	if volumeID := conf.GetVolumeId(); volumeID != "" {
		volumeIDs = append(volumeIDs, volumeID)
	}

	// Filter each child directive against the Space's engine, volumes and
	// session peer.
	engineID, sessionPeerID := conf.GetEngineId(), conf.GetSessionPeerId()
	return func(inst directive.Instance) (bool, error) {
		return bridgeDirective(inst.GetDirective(), engineID, sessionPeerID, volumeIDs, appPluginIDs), nil
	}
}

// bridgeDirective reports whether dir resolves on the parent bus. World engine
// and operation lookups forward only for engineID, so a Space plugin cannot
// reach another Space's World. An empty engine ID would match any engine and
// stays inside. Volume lookups forward only for volumeIDs. Signing and session
// transport lookups forward only for the session's peer, whose running Session
// holds the key and Bifrost bus on the parent. The host controllers that ask
// each fix their own signing context. Plugin root admission forwards, since
// the device's approvals are on the parent. A Flowgraph node type lookup forwards
// only for engineID and only when it observes, so a generation can tell what is
// supplied without starting a plugin or compiling a node. Space plugin loads,
// manifests, and RPC services stay inside the generation.
func bridgeDirective(dir directive.Directive, engineID, sessionPeerID string, volumeIDs, appPluginIDs []string) bool {
	switch d := dir.(type) {
	case bldr_plugin.LoadPlugin:
		return slices.Contains(appPluginIDs, d.LoadPluginID())
	case world.LookupWorldEngine:
		return engineID != "" && d.LookupWorldEngineID() == engineID
	case world.LookupWorldOp:
		return engineID != "" && d.LookupWorldOpEngineID() == engineID
	case volume.LookupVolume:
		return slices.Contains(volumeIDs, d.LookupVolumeID())
	case volume.BuildObjectStoreAPI:
		return slices.Contains(volumeIDs, d.BuildObjectStoreAPIVolumeID())
	case peer.SignWithPeer:
		return sessionPeerID != "" && d.SignWithPeerID().String() == sessionPeerID
	case transport.LookupSessionTransport:
		return sessionPeerID != "" && d.SessionPeerID().String() == sessionPeerID
	case track.LookupSession:
		return sessionPeerID != "" && d.LookupTrackSessionPeerID().String() == sessionPeerID
	case objecttype.LookupObjectType, s4wave_objecttype_registry.LookupObjectTypeMetadata, plugin_host_root.LookupRoot:
		// A process binding derives a bound node's state and ports from the
		// metadata, so it resolves where the type does.
		return true
	case s4wave_flowgraph.LookupFlowgraphNodeType:
		return engineID != "" && d.LookupFlowgraphNodeTypeEngineID() == engineID && d.LookupFlowgraphNodeTypeObserves()
	case bldr_plugin.AdmitPluginRoot:
		// The device's approvals live on the parent, keyed by the asking peer.
		return true
	default:
		return false
	}
}

// parentFilter forwards parent lookups into the generation that answers them.
func parentFilter(instanceKey string, appPluginIDs []string) func(directive.Instance) (bool, error) {
	return func(inst directive.Instance) (bool, error) {
		return parentDirective(inst.GetDirective(), instanceKey, appPluginIDs), nil
	}
}

// parentDirective reports whether dir on the parent bus resolves in the
// generation: LookupPluginScheduler, so session status sees its scheduler,
// loads of this Space's plugin installation, so the daemon can reach a Space
// plugin that registered a handler, and the pinned files of a Space plugin
// execution, so a browser can load the viewers it registered. An empty
// instanceKey forwards no loads. App plugin loads and files stay on the parent.
func parentDirective(dir directive.Directive, instanceKey string, appPluginIDs []string) bool {
	switch d := dir.(type) {
	case bldr_plugin.LookupPluginScheduler:
		return true
	case bldr_plugin.LoadPlugin:
		return instanceKey != "" &&
			d.LoadPluginInstanceKey() == instanceKey &&
			!slices.Contains(appPluginIDs, d.LoadPluginID())
	case unixfs_access.AccessUnixFS:
		return pinnedPluginFiles(d.AccessUnixFSID(), appPluginIDs)
	default:
		return false
	}
}

// pinnedPluginFiles reports whether fsID selects the dist or assets files of a
// Space plugin pinned to a manifest root. The root selects the exact content,
// so every generation that answers serves the same files.
func pinnedPluginFiles(fsID string, appPluginIDs []string) bool {
	// Cut the assets or dist prefix from the filesystem ID.
	artifactID, ok := strings.CutPrefix(fsID, bldr_plugin.PluginAssetsFsIdPrefix)
	if !ok {
		artifactID, ok = strings.CutPrefix(fsID, bldr_plugin.PluginDistFsIdPrefix)
	}
	if !ok {
		return false
	}

	// Require a Space plugin pinned to a manifest root.
	pluginID, manifestRoot, err := bldr_plugin.ParsePluginArtifactID(artifactID, false)
	return err == nil && manifestRoot != "" && !slices.Contains(appPluginIDs, pluginID)
}
