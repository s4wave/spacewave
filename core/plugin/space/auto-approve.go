package plugin_space

import (
	"context"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_trust "github.com/s4wave/spacewave/bldr/manifest/trust"
	plugin_approval "github.com/s4wave/spacewave/core/plugin/approval"
	space "github.com/s4wave/spacewave/core/space"
	s4wave_plugin_approval "github.com/s4wave/spacewave/sdk/plugin/approval"
	"github.com/sirupsen/logrus"
)

// autoApproveCandidate is one manifest root queued for Device-policy auto-approval.
type autoApproveCandidate struct {
	// key pairs the plugin ID and manifest root hash.
	key sourceRoot
	// rev is the manifest revision logged in the audit entry.
	rev uint64
}

// policyBus returns the trusted parent bus that serves DevicePolicy, trusted
// release roots, and plugin Approvals, falling back to the controller's own
// bus when running without a parent manifest source.
func (c *Controller) policyBus() bus.Bus {
	if c.manifestSource != nil {
		return c.manifestSource
	}
	return c.GetBus()
}

// policySpaceID returns the Space shared object ID used to look up
// DevicePolicy.LaunchApproval. Production Space mounts pass the Space engine
// ID ("space/<provider>/<account>/<spaceID>") in Config.SpaceId and
// Config.EngineId; tests may pass a bare Space ID without slashes.
func (c *Controller) policySpaceID() string {
	// Extract the Space shared object ID from an engine-formatted identifier.
	conf := c.GetConfig()
	if id, ok := space.SpaceIdFromEngineId(conf.GetSpaceId()); ok {
		return id
	}
	if id, ok := space.SpaceIdFromEngineId(conf.GetEngineId()); ok {
		return id
	}

	// Accept a bare Space ID when no engine prefix is present, refusing malformed paths.
	raw := conf.GetSpaceId()
	if raw == "" || strings.Contains(raw, "/") {
		return ""
	}
	return raw
}

// hasSourceRoot reports whether key was supplied by the trusted parent source.
func (c *Controller) hasSourceRoot(key sourceRoot) bool {
	var found bool
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		_, found = c.sourceRoots[key]
	})
	return found
}

// autoApproveRoots records ALLOWED plugin approvals for unchecked roots of
// pluginID when this Device's local DevicePolicy opts this Space into
// auto_approve_plugins. Trusted release roots and explicit prior decisions
// (such as DECLINED or TURNED_OFF) are preserved untouched.
func (c *Controller) autoApproveRoots(
	ctx context.Context,
	loads *pluginLoads,
	pluginID string,
	refs []*manifest.ManifestRef,
) {
	// Skip work unless this Space and session peer are opted into auto-approval.
	if len(refs) == 0 || pluginID == "" || loads == nil || loads.catalog == nil {
		return
	}
	spaceID := c.policySpaceID()
	peerID := c.GetConfig().GetSessionPeerId()
	if spaceID == "" || peerID == "" || !loads.catalog.currentPolicy().AutoApprovesPlugins(spaceID) {
		return
	}

	// Filter to unchecked roots that were not supplied by the trusted parent source.
	if loads.autoApproveChecked == nil {
		loads.autoApproveChecked = make(map[sourceRoot]struct{})
	}
	var pending []autoApproveCandidate
	seen := make(map[sourceRoot]struct{}, len(refs))
	for _, ref := range refs {
		root := manifestRoot(ref)
		if root == "" {
			continue
		}
		key := sourceRoot{pluginID: pluginID, root: root}
		if _, done := loads.autoApproveChecked[key]; done {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if c.hasSourceRoot(key) {
			loads.autoApproveChecked[key] = struct{}{}
			continue
		}
		pending = append(pending, autoApproveCandidate{key: key, rev: ref.GetMeta().GetRev()})
	}
	if len(pending) == 0 {
		return
	}

	// Skip roots already trusted by the host's signed release or dev trust set.
	policyBus := c.policyBus()
	trusted, trustedRef, err := bldr_manifest_trust.ExLookupTrustedRoots(ctx, policyBus, true)
	if trustedRef != nil {
		defer trustedRef.Release()
	}
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, c.GetLogger(), err, "failed to look up trusted roots for auto-approve")
	} else if trusted != nil {
		remaining := pending[:0]
		for _, cand := range pending {
			if trusted.Has(bldr_manifest_trust.Root{PluginID: cand.key.pluginID, ManifestRoot: cand.key.root}) {
				loads.autoApproveChecked[cand.key] = struct{}{}
				continue
			}
			remaining = append(remaining, cand)
		}
		pending = remaining
		if len(pending) == 0 {
			return
		}
	}

	// Look up the device-local Approvals owner on the trusted parent bus.
	approvals, _, approvalsRef, err := bus.ExecWaitValue[plugin_approval.LookupPluginApprovalsValue](
		ctx,
		policyBus,
		plugin_approval.NewLookupPluginApprovals(),
		bus.ReturnIfIdle(true),
		nil,
		nil,
	)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, c.GetLogger(), err, "failed to look up plugin approvals for auto-approve")
		return
	}
	if approvalsRef == nil || approvals == nil {
		return
	}
	defer approvalsRef.Release()

	// Record ALLOWED for each undecided root without overwriting explicit refusals.
	le := c.GetLogger()
	for _, cand := range pending {
		existing, err := approvals.Get(ctx, peerID, cand.key.pluginID, cand.key.root)
		if err != nil {
			warnOnErrorUnlessCanceled(ctx, le, err, "failed to read plugin approval before auto-approve")
			continue
		}
		if existing != nil && existing.GetState() != s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_UNKNOWN {
			loads.autoApproveChecked[cand.key] = struct{}{}
			continue
		}
		err = approvals.Set(ctx, peerID, &s4wave_plugin_approval.PluginApproval{
			PluginId:     cand.key.pluginID,
			ManifestRoot: cand.key.root,
			State:        s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED,
		})
		if err != nil {
			warnOnErrorUnlessCanceled(ctx, le, err, "failed to auto-approve plugin manifest root")
			continue
		}
		loads.autoApproveChecked[cand.key] = struct{}{}
		le.WithFields(logrus.Fields{
			"space-id":      spaceID,
			"peer-id":       peerID,
			"plugin-id":     cand.key.pluginID,
			"manifest-root": cand.key.root,
			"manifest-rev":  cand.rev,
		}).Info("auto-approved plugin manifest root via DevicePolicy")
	}
}
