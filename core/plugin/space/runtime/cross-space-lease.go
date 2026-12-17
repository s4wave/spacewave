package plugin_space_runtime

import (
	"context"
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
)

// crossSpaceLeaseKind identifies whether a lease governs a World read handle or
// a target plugin service stream.
type crossSpaceLeaseKind int

const (
	// crossSpaceLeaseKindWorld governs an OpenWorldView handle.
	crossSpaceLeaseKindWorld crossSpaceLeaseKind = iota + 1
	// crossSpaceLeaseKindService governs an OpenService stream.
	crossSpaceLeaseKindService
)

// crossSpaceLeaseState mirrors CrossSpaceLease.tla's LeaseStates.
type crossSpaceLeaseState int

const (
	// crossSpaceLeaseOpen means the lease is live and delivering events.
	crossSpaceLeaseOpen crossSpaceLeaseState = iota + 1
	// crossSpaceLeaseDraining means cancellation has started with an end cause.
	crossSpaceLeaseDraining
	// crossSpaceLeaseClosed means the lease is completely ended.
	crossSpaceLeaseClosed
)

// crossSpaceTargetState records the live mount and SharedObject role state of
// one target Space on this Device.
type crossSpaceTargetState struct {
	// mounted reports whether the target Space is currently mounted and unlocked.
	mounted bool
	// roleOK reports whether this Device's SharedObject role in the target
	// permits read access and is not authoritatively sync-denied.
	roleOK bool
	// reason describes why mounted or roleOK is false.
	reason string
}

// crossSpaceLease tracks one active cross-Space handle in the generation's
// single lease table (CrossSpaceLease.tla).
type crossSpaceLease struct {
	// id uniquely identifies the lease within the table.
	id uint64
	// kind distinguishes World-read and service-call leases.
	kind crossSpaceLeaseKind
	// pluginID is the calling plugin in the source Space.
	pluginID string
	// target is the target Space address.
	target *device_policy.SpaceAddress
	// targetKey is the canonical map key for target.
	targetKey string
	// grantID is the DevicePolicy grant ID that admitted this lease.
	grantID string
	// worldScopes holds the minted WorldReadScope snapshot for world leases.
	worldScopes []*device_policy.WorldReadScope
	// servicePluginID is the target plugin ID for service leases.
	servicePluginID string
	// serviceID is the target SRPC service ID for service leases.
	serviceID string
	// serviceParams holds the required ScopeParams for service leases.
	serviceParams []*device_policy.ScopeParam
	// serviceParamsUnrestricted records that the lease was opened under a
	// service grant with zero ScopeParams, so adding restricting params later
	// counts as narrowing and revokes this lease.
	serviceParamsUnrestricted bool
	// state is the lease lifecycle state (open -> draining -> closed).
	state crossSpaceLeaseState
	// endCode records the canonical cross-space/* termination code when draining/closed.
	endCode string
	// cancel terminates the underlying handle or stream with endCode.
	// Callbacks are invoked outside bcast lock and MUST NOT block; delivery
	// paths should also verify isLeaseOpen before forwarding events.
	cancel func(code string)
}

// crossSpaceLeaseTable is the single per-generation owner of DevicePolicy grant
// snapshots, target Space reach states, and active handle revocation. It
// implements the state machine checked in CrossSpaceLease.tla.
type crossSpaceLeaseTable struct {
	// source is the fixed source Space address of this generation.
	source *device_policy.SpaceAddress
	// bcast guards all mutable fields and wakes WatchReach streams on every change.
	bcast broadcast.Broadcast
	// rev increments on every policy or target-state transition.
	rev uint64
	// policy is the latest DevicePolicy snapshot observed from PolicyStore.
	policy *device_policy.DevicePolicy
	// targets maps targetKey -> live mount and role state.
	targets map[string]crossSpaceTargetState
	// leases maps leaseID -> active lease.
	leases map[uint64]*crossSpaceLease
	// nextLeaseID allocates monotonically increasing lease IDs.
	nextLeaseID uint64
}

// newCrossSpaceLeaseTable constructs an empty lease table for source.
func newCrossSpaceLeaseTable(source *device_policy.SpaceAddress, initial *device_policy.DevicePolicy) *crossSpaceLeaseTable {
	if initial == nil {
		initial = &device_policy.DevicePolicy{}
	}
	return &crossSpaceLeaseTable{
		source:  source.CloneVT(),
		policy:  initial.CloneVT(),
		targets: make(map[string]crossSpaceTargetState),
		leases:  make(map[uint64]*crossSpaceLease),
	}
}

// spaceAddressKey returns the canonical map key for addr.
func spaceAddressKey(addr *device_policy.SpaceAddress) string {
	return addr.GetProviderId() + "\x00" + addr.GetAccountId() + "\x00" + addr.GetSpaceId()
}

// reconcilePolicy replaces the current policy snapshot and immediately cancels
// every open lease whose grant was removed or narrowed below its minted scope.
func (t *crossSpaceLeaseTable) reconcilePolicy(next *device_policy.DevicePolicy) {
	// Collect cancellations under lock, then invoke callbacks outside lock.
	if next == nil {
		next = &device_policy.DevicePolicy{}
	}
	type pendingCancel struct {
		fn   func(code string)
		code string
	}
	var toCancel []pendingCancel

	// Update the policy snapshot under lock and cancel leases no longer covered.
	t.bcast.HoldLock(func(signal func(), _ func() <-chan struct{}) {
		t.policy = next.CloneVT()
		t.rev++
		for id, lease := range t.leases {
			if lease.state != crossSpaceLeaseOpen {
				continue
			}
			grant := t.policy.CrossSpaceGrantFor(t.source, lease.pluginID, lease.target)
			if !leaseCoveredByGrant(lease, grant) {
				lease.state = crossSpaceLeaseDraining
				lease.endCode = s4wave_space_bridge.ErrCodeRevoked
				if lease.cancel != nil {
					toCancel = append(toCancel, pendingCancel{fn: lease.cancel, code: lease.endCode})
				}
				lease.state = crossSpaceLeaseClosed
				delete(t.leases, id)
			}
		}
		signal()
	})

	// Deliver revocation callbacks outside the lock to avoid lock inversion.
	for _, item := range toCancel {
		item.fn(item.code)
	}
}

// setTargetState updates target's live mount and role state and immediately
// cancels open leases on target when it unmounts or loses role permission.
func (t *crossSpaceLeaseTable) setTargetState(target *device_policy.SpaceAddress, state crossSpaceTargetState) {
	// Update state and gather affected leases under lock.
	key := spaceAddressKey(target)
	type pendingCancel struct {
		fn   func(code string)
		code string
	}
	var toCancel []pendingCancel

	// Update target state under lock and cancel open leases if target is unusable.
	t.bcast.HoldLock(func(signal func(), _ func() <-chan struct{}) {
		// Skip broadcast when target state is unchanged.
		prev, existed := t.targets[key]
		if existed && prev == state {
			return
		}
		t.targets[key] = state
		t.rev++

		// Cancel every open lease on this target if unmounted or role-denied.
		endCode := ""
		if !state.mounted {
			endCode = s4wave_space_bridge.ErrCodeTargetUnmounted
		} else if !state.roleOK {
			endCode = s4wave_space_bridge.ErrCodeTargetDenied
		}
		if endCode != "" {
			for id, lease := range t.leases {
				if lease.state != crossSpaceLeaseOpen || lease.targetKey != key {
					continue
				}
				lease.state = crossSpaceLeaseDraining
				lease.endCode = endCode
				if lease.cancel != nil {
					toCancel = append(toCancel, pendingCancel{fn: lease.cancel, code: endCode})
				}
				lease.state = crossSpaceLeaseClosed
				delete(t.leases, id)
			}
		}
		signal()
	})

	// Deliver termination callbacks outside the lock.
	for _, item := range toCancel {
		item.fn(item.code)
	}
}

// clearTargetState removes cached mount/role state when the last observer for
// target stops, preventing a later re-grant from observing stale READY state.
func (t *crossSpaceLeaseTable) clearTargetState(target *device_policy.SpaceAddress) {
	// Delete the cached target state under lock and wake WatchReach if present.
	key := spaceAddressKey(target)
	t.bcast.HoldLock(func(signal func(), _ func() <-chan struct{}) {
		if _, exists := t.targets[key]; !exists {
			return
		}
		delete(t.targets, key)
		t.rev++
		signal()
	})
}

// openWorldLease validates grant, target mount, and target role atomically and
// records an open World-read lease bound to cancel.
func (t *crossSpaceLeaseTable) openWorldLease(
	pluginID string,
	target *device_policy.SpaceAddress,
	cancel func(code string),
) (uint64, *device_policy.CrossSpaceGrant, error) {
	// Atomically check policy + target state and register the lease.
	var leaseID uint64
	var grant *device_policy.CrossSpaceGrant
	var err error
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Verify a world_read grant covers target and target is ready.
		grant = t.policy.CrossSpaceGrantFor(t.source, pluginID, target)
		if grant == nil || len(grant.GetWorldRead()) == 0 {
			err = s4wave_space_bridge.NewError(
				s4wave_space_bridge.ErrCodeUnbridged,
				"no world_read bridge grant for "+target.GetSpaceId()+"; run: "+
					s4wave_space_bridge.BuildGrantCLIHint(t.source.GetSpaceId(), target.GetSpaceId(), pluginID),
			)
			return
		}
		if reachErr := t.checkTargetReadyLocked(target); reachErr != nil {
			err = reachErr
			return
		}

		// Mint and record the open lease bound to the grant's current world scopes.
		t.nextLeaseID++
		leaseID = t.nextLeaseID
		scopes := make([]*device_policy.WorldReadScope, len(grant.GetWorldRead()))
		for i, s := range grant.GetWorldRead() {
			scopes[i] = s.CloneVT()
		}
		t.leases[leaseID] = &crossSpaceLease{
			id:          leaseID,
			kind:        crossSpaceLeaseKindWorld,
			pluginID:    pluginID,
			target:      target.CloneVT(),
			targetKey:   spaceAddressKey(target),
			grantID:     grant.GetGrantId(),
			worldScopes: scopes,
			state:       crossSpaceLeaseOpen,
			cancel:      cancel,
		}
	})
	return leaseID, grant, err
}

// openServiceLease validates grant, target mount, and target role atomically
// and records an open service-call lease bound to cancel.
func (t *crossSpaceLeaseTable) openServiceLease(
	pluginID string,
	target *device_policy.SpaceAddress,
	targetPluginID string,
	serviceID string,
	cancel func(code string),
) (uint64, *device_policy.CrossSpaceGrant, error) {
	// Atomically check policy + target state and register the lease.
	var leaseID uint64
	var grant *device_policy.CrossSpaceGrant
	var err error
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Verify a service_call grant covers targetPluginID/serviceID and target is ready.
		grant = t.policy.CrossSpaceGrantFor(t.source, pluginID, target)
		if !device_policy.CrossSpaceGrantCoversServiceCall(grant, targetPluginID, serviceID, nil) {
			err = s4wave_space_bridge.NewError(
				s4wave_space_bridge.ErrCodeUnbridged,
				"no service_call bridge grant for "+targetPluginID+"/"+serviceID+" in "+target.GetSpaceId()+"; run: "+
					s4wave_space_bridge.BuildGrantCLIHint(t.source.GetSpaceId(), target.GetSpaceId(), pluginID),
			)
			return
		}
		if reachErr := t.checkTargetReadyLocked(target); reachErr != nil {
			err = reachErr
			return
		}

		// Mint and record the open service lease with its admitted scope parameters.
		var params []*device_policy.ScopeParam
		for _, sc := range grant.GetServiceCall() {
			if sc.GetPluginId() == targetPluginID && sc.GetServiceId() == serviceID {
				for _, p := range sc.GetParams() {
					params = append(params, p.CloneVT())
				}
				break
			}
		}
		t.nextLeaseID++
		leaseID = t.nextLeaseID
		t.leases[leaseID] = &crossSpaceLease{
			id:                        leaseID,
			kind:                      crossSpaceLeaseKindService,
			pluginID:                  pluginID,
			target:                    target.CloneVT(),
			targetKey:                 spaceAddressKey(target),
			grantID:                   grant.GetGrantId(),
			servicePluginID:           targetPluginID,
			serviceID:                 serviceID,
			serviceParams:             params,
			serviceParamsUnrestricted: len(params) == 0,
			state:                     crossSpaceLeaseOpen,
			cancel:                    cancel,
		}
	})
	return leaseID, grant, err
}

// closeLease removes a consumer-closed lease from the table without invoking
// its cancellation callback.
func (t *crossSpaceLeaseTable) closeLease(leaseID uint64) {
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if lease, ok := t.leases[leaseID]; ok {
			lease.state = crossSpaceLeaseClosed
			delete(t.leases, leaseID)
		}
	})
}

// activeLeaseCount returns the number of currently open leases.
func (t *crossSpaceLeaseTable) activeLeaseCount() int {
	var count int
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		count = len(t.leases)
	})
	return count
}

// isLeaseOpen reports whether leaseID is still open in the table.
func (t *crossSpaceLeaseTable) isLeaseOpen(leaseID uint64) bool {
	var open bool
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		lease, ok := t.leases[leaseID]
		open = ok && lease.state == crossSpaceLeaseOpen
	})
	return open
}

// reachSnapshot returns the current WatchReachResponse for pluginID and the
// table revision + wait channel for the next change.
func (t *crossSpaceLeaseTable) reachSnapshot(
	pluginID string,
	requested []*device_policy.SpaceAddress,
) (*s4wave_space_bridge.WatchReachResponse, uint64, <-chan struct{}) {
	// Build a consistent snapshot under the broadcast lock.
	var resp *s4wave_space_bridge.WatchReachResponse
	var rev uint64
	var waitCh <-chan struct{}
	t.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		// Record the revision and select requested or granted target Spaces.
		rev = t.rev
		waitCh = getWaitCh()
		var targets []*device_policy.SpaceAddress
		if len(requested) > 0 {
			targets = make([]*device_policy.SpaceAddress, 0, len(requested))
			for _, addr := range requested {
				if addr != nil {
					targets = append(targets, addr.CloneVT())
				}
			}
		} else {
			for _, grant := range t.policy.CrossSpaceGrantsFor(t.source, pluginID) {
				targets = append(targets, grant.GetTarget().CloneVT())
			}
		}

		// Compute each target's current reach state and package the snapshot.
		reaches := make([]*s4wave_space_bridge.GrantReach, 0, len(targets))
		for _, target := range targets {
			reaches = append(reaches, t.buildGrantReachLocked(pluginID, target))
		}
		resp = &s4wave_space_bridge.WatchReachResponse{
			PolicyRevision: t.policy.GetRevision(),
			Reaches:        reaches,
		}
	})
	return resp, rev, waitCh
}

// grantedTargets returns all distinct target SpaceAddresses currently granted
// to any plugin in this source Space.
func (t *crossSpaceLeaseTable) grantedTargets() []*device_policy.SpaceAddress {
	var out []*device_policy.SpaceAddress
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		seen := make(map[string]struct{})
		for _, grant := range t.policy.GetCrossSpaceGrant() {
			if !device_policy.SpaceAddressEqual(grant.GetSource(), t.source) {
				continue
			}
			key := spaceAddressKey(grant.GetTarget())
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, grant.GetTarget().CloneVT())
		}
	})
	return out
}

// checkTargetReadyLocked checks target mount and role state while holding bcast.
func (t *crossSpaceLeaseTable) checkTargetReadyLocked(target *device_policy.SpaceAddress) error {
	state := t.targets[spaceAddressKey(target)]
	if !state.mounted {
		reason := state.reason
		if reason == "" {
			reason = "target Space " + target.GetSpaceId() + " is not mounted on this Device"
		}
		return s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeTargetUnmounted, reason)
	}
	if !state.roleOK {
		reason := state.reason
		if reason == "" {
			reason = "this Device lacks read role in target Space " + target.GetSpaceId()
		}
		return s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeTargetDenied, reason)
	}
	return nil
}

// buildGrantReachLocked derives one GrantReach entry while holding bcast.
func (t *crossSpaceLeaseTable) buildGrantReachLocked(pluginID string, target *device_policy.SpaceAddress) *s4wave_space_bridge.GrantReach {
	// Return UNBRIDGED with copy-paste CLI hint when no grant matches.
	grant := t.policy.CrossSpaceGrantFor(t.source, pluginID, target)
	if grant == nil {
		return &s4wave_space_bridge.GrantReach{
			Target:  target.CloneVT(),
			Reach:   s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_UNBRIDGED,
			Reason:  "no Device-local cross-Space grant authorizes this bridge",
			CliHint: s4wave_space_bridge.BuildGrantCLIHint(t.source.GetSpaceId(), target.GetSpaceId(), pluginID),
		}
	}

	// Copy effective scopes onto the reach report.
	out := &s4wave_space_bridge.GrantReach{
		GrantId:     grant.GetGrantId(),
		Target:      target.CloneVT(),
		WorldRead:   slices.Clone(grant.GetWorldRead()),
		ServiceCall: slices.Clone(grant.GetServiceCall()),
	}
	state := t.targets[spaceAddressKey(target)]
	switch {
	case !state.mounted:
		out.Reach = s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_TARGET_UNMOUNTED
		out.Reason = state.reason
		if out.Reason == "" {
			out.Reason = "target Space is not mounted on this Device"
		}
	case !state.roleOK:
		out.Reach = s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_TARGET_DENIED
		out.Reason = state.reason
		if out.Reason == "" {
			out.Reason = "this Device lacks read role in target Space"
		}
	default:
		out.Reach = s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_READY
	}
	return out
}

// leaseCoveredByGrant reports whether grant still covers lease's minted scope.
func leaseCoveredByGrant(lease *crossSpaceLease, grant *device_policy.CrossSpaceGrant) bool {
	if grant == nil {
		return false
	}
	switch lease.kind {
	case crossSpaceLeaseKindWorld:
		return device_policy.CrossSpaceGrantCoversWorldReadSet(grant, lease.worldScopes)
	case crossSpaceLeaseKindService:
		return device_policy.CrossSpaceGrantCoversServiceLease(
			grant,
			lease.servicePluginID,
			lease.serviceID,
			lease.serviceParams,
			lease.serviceParamsUnrestricted,
		)
	default:
		return false
	}
}

// waitChange blocks until the table revision advances beyond lastRev or ctx ends.
func (t *crossSpaceLeaseTable) waitChange(ctx context.Context, lastRev uint64) error {
	for {
		var cur uint64
		var waitCh <-chan struct{}
		t.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			cur = t.rev
			waitCh = getWaitCh()
		})
		if cur != lastRev {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}
