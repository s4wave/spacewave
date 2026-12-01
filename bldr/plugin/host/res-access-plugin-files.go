package plugin_host

import (
	"context"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
)

// PluginFilesResolver resolves AccessUnixFS for the files of one pinned
// plugin artifact by mounting that manifest's files while the directive is
// referenced.
//
// It adds no value of its own: the mount publishes the files under the
// artifact's filesystem IDs, as a running execution of the same root does. A
// reader holding the directive therefore always has a publisher once the mount
// is up, even while the execution that first served the root ends. Until the
// mount publishes, the resolver stays busy, so a reader that returns when the
// directive idles waits for the files instead of missing them.
type PluginFilesResolver struct {
	// c is the scheduler that mounts the manifest.
	c PluginHostScheduler
	// pluginID, instanceKey and manifestRoot select the exact manifest.
	pluginID, instanceKey, manifestRoot string
}

// ResolveAccessPluginFiles returns a PluginFilesResolver when dir names the
// assets or dist files of a pinned artifact, and nil for any other filesystem.
func ResolveAccessPluginFiles(c PluginHostScheduler, dir unixfs_access.AccessUnixFS, instanceKey string) *PluginFilesResolver {
	// Select the pinned artifact the filesystem ID names.
	artifactID, prefix := srpc.CheckStripPrefix(dir.AccessUnixFSID(), []string{bldr_plugin.PluginDistFsIdPrefix, bldr_plugin.PluginAssetsFsIdPrefix})
	if prefix == "" {
		return nil
	}
	pluginID, manifestRoot, err := bldr_plugin.ParsePluginArtifactID(artifactID, false)
	if err != nil || manifestRoot == "" {
		return nil
	}
	return &PluginFilesResolver{c: c, pluginID: pluginID, instanceKey: instanceKey, manifestRoot: manifestRoot}
}

// PluginID returns the plugin whose files the resolver mounts.
func (r *PluginFilesResolver) PluginID() string {
	return r.pluginID
}

// Resolve mounts the manifest until ctx ends, idle while its files are published.
func (r *PluginFilesResolver) Resolve(ctx context.Context, handler directive.ResolverHandler) error {
	// Mount the exact manifest's files until the directive is released.
	ref, release := r.c.AddAssetsPluginReference(r.pluginID, r.instanceKey, r.manifestRoot)
	defer release()

	// Report idle only while the mount publishes the files.
	stateCtr := ref.GetPluginLoadStateCtr()
	var current bldr_plugin.PluginLoadState
	for {
		next, err := stateCtr.WaitValueChange(ctx, current, nil)
		if err != nil {
			return err
		}
		current = next
		if next.GetManifestRoot() != "" {
			handler.MarkIdle(true)
			continue
		}
		if next.GetInitialCapabilityRegistrationState() == bldr_plugin.InitialCapabilityRegistrationFailed {
			if err := next.GetStartupError(); err != nil {
				return err
			}
			return errors.Errorf("plugin %s: exact manifest %s is unavailable", r.pluginID, r.manifestRoot)
		}
		handler.MarkIdle(false)
	}
}

// _ is a type assertion
var _ directive.Resolver = (*PluginFilesResolver)(nil)
