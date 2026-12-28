package plugin_space

import (
	"maps"
	"slices"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// UnadmittedInstall lists a plugin's refused preferred builds per platform when
// the Space withholds them from the scheduler or keeps an admitted fallback
// running. The Space reports the approval wait from this record.
type UnadmittedInstall struct {
	// Manifests lists each platform's refused preferred build, in candidate order.
	Manifests []*manifest.ManifestRef
	// OpenPlatforms lists preferred platform IDs whose build is admitted or
	// pending, suppressing lower-priority refused platforms in AwaitingApproval.
	OpenPlatforms []string
	// PeerID is the peer that has to approve a build.
	PeerID string
	// Since is when the Space first listed these builds.
	Since *timestamp.Timestamp
	// hasAdmitted reports that an admitted fallback can run while a preferred
	// build waits, so WatchAwaitingApproval ignores it.
	hasAdmitted bool
}

// preferredRefused compares candidates with its open subsequence (admitted or
// pending builds), returning each platform's refused preferred build and the
// preferred platforms that remain open. Stale predecessors are omitted once
// their platform has been seen.
func preferredRefused(candidates, open []*manifest.ManifestRef) (refused []*manifest.ManifestRef, openPlatforms []string) {
	// Skip work when no candidate was refused.
	if len(open) == len(candidates) {
		return nil, nil
	}

	// Classify only the first candidate seen for each platform.
	seen := make(map[string]struct{}, len(candidates))
	openIdx := 0
	for _, ref := range candidates {
		isOpen := openIdx < len(open) && open[openIdx] == ref
		if isOpen {
			openIdx++
		}
		platformID := ref.GetMeta().GetPlatformId()
		if _, ok := seen[platformID]; ok {
			continue
		}
		seen[platformID] = struct{}{}
		if isOpen {
			openPlatforms = append(openPlatforms, platformID)
		} else {
			refused = append(refused, ref)
		}
	}
	return refused, openPlatforms
}

// AwaitingApproval returns the status that shows the plugin waiting for
// approval for the lowest-rank refused build in platforms. It returns nil when
// no refused build runs on platforms or when a preferred runnable platform is
// open (admitted or pending).
func (u *UnadmittedInstall) AwaitingApproval(platforms map[string]struct{}) *bldr_plugin.PluginSwap {
	// Find the lowest-rank refused build this device can run.
	best := -1
	bestRank := 0
	for i, ref := range u.Manifests {
		platformID := ref.GetMeta().GetPlatformId()
		if _, ok := platforms[platformID]; !ok {
			continue
		}
		rank := bldr_platform.PreferenceRank(platformID)
		if best < 0 || rank < bestRank {
			best, bestRank = i, rank
		}
	}
	if best < 0 {
		return nil
	}

	// Suppress lower-priority waits when a preferred runnable platform is open.
	for _, platformID := range u.OpenPlatforms {
		if _, ok := platforms[platformID]; !ok {
			continue
		}
		if bldr_platform.PreferenceRank(platformID) < bestRank {
			return nil
		}
	}

	// Return the same status that a scheduler reports for a build it can't
	// start yet.
	ref := u.Manifests[best]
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
func (c *Controller) setUnadmitted(peerID string, refused map[string]UnadmittedInstall) {
	c.unadmittedBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Keep the entry of each plugin whose builds and flags are the same.
		next := make(map[string]*UnadmittedInstall, len(refused))
		for pluginID, entry := range refused {
			prev := c.unadmitted[pluginID]
			if prev != nil && prev.PeerID == peerID && prev.hasAdmitted == entry.hasAdmitted &&
				slices.EqualFunc(prev.Manifests, entry.Manifests, (*manifest.ManifestRef).EqualVT) &&
				slices.Equal(prev.OpenPlatforms, entry.OpenPlatforms) {
				next[pluginID] = prev
				continue
			}
			entry.PeerID = peerID
			entry.Since = timestamp.Now()
			next[pluginID] = &entry
		}

		// Wake the readers only when the list changed.
		if !maps.Equal(c.unadmitted, next) {
			c.unadmitted = next
			broadcast()
		}
	})
}
