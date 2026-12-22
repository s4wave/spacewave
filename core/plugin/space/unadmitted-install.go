package plugin_space

import (
	"maps"
	"slices"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// UnadmittedInstall lists a plugin's builds when none of them can run on this
// device until someone approves one. The Space doesn't ask the scheduler to
// load these builds, so the scheduler can't report that they are waiting for
// approval. The Space reports it from this list.
type UnadmittedInstall struct {
	// Manifests lists the builds for every platform, the preferred one first.
	Manifests []*manifest.ManifestRef
	// PeerID is the peer that has to approve a build.
	PeerID string
	// Since is when the Space first listed these builds.
	Since *timestamp.Timestamp
}

// AwaitingApproval returns the status that shows the plugin waiting for
// approval. The status contains the first build that runs on one of platforms.
// It is nil when none of the builds do, because the plugin couldn't start here
// even after an approval.
func (u *UnadmittedInstall) AwaitingApproval(platforms map[string]struct{}) *bldr_plugin.PluginSwap {
	// Find the first build this device can run.
	i := slices.IndexFunc(u.Manifests, func(ref *manifest.ManifestRef) bool {
		_, ok := platforms[ref.GetMeta().GetPlatformId()]
		return ok
	})
	if i < 0 {
		return nil
	}

	// Return the same status that a scheduler reports for a build it can't
	// start yet.
	ref := u.Manifests[i]
	return &bldr_plugin.PluginSwap{State: &bldr_plugin.PluginSwap_AwaitingApproval{
		AwaitingApproval: &bldr_plugin.PluginSwapAwaitingApproval{
			CandidateManifestRef: ref.GetManifestRef().MarshalB58(),
			CandidateManifestRev: ref.GetMeta().GetRev(),
			PeerId:               u.PeerID,
			SinceAt:              u.Since,
		},
	}}
}

// GetUnadmittedInstallsAndWaitCh returns the plugins that wait for this device
// to approve a build, by plugin ID, and a channel that closes when the list
// changes. The caller must not modify the installs.
func (c *Controller) GetUnadmittedInstallsAndWaitCh() (map[string]*UnadmittedInstall, <-chan struct{}) {
	var installs map[string]*UnadmittedInstall
	var ch <-chan struct{}
	c.unadmittedBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		installs, ch = maps.Clone(c.unadmitted), getWaitCh()
	})
	return installs, ch
}

// setUnadmitted replaces the list with the unapproved builds that a reconcile
// pass found for each plugin. A plugin keeps its Since time while its builds
// stay the same.
func (c *Controller) setUnadmitted(peerID string, refused map[string][]*manifest.ManifestRef) {
	c.unadmittedBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Keep the entry of each plugin whose builds are the same.
		next := make(map[string]*UnadmittedInstall, len(refused))
		for pluginID, refs := range refused {
			prev := c.unadmitted[pluginID]
			if prev != nil && slices.EqualFunc(prev.Manifests, refs, (*manifest.ManifestRef).EqualVT) {
				next[pluginID] = prev
				continue
			}
			next[pluginID] = &UnadmittedInstall{Manifests: refs, PeerID: peerID, Since: timestamp.Now()}
		}

		// Wake the readers only when the list changed.
		if !maps.Equal(c.unadmitted, next) {
			c.unadmitted = next
			broadcast()
		}
	})
}
