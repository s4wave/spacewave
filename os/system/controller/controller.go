// Package os_system_controller runs a placed os/system node. It serves the
// release the node binds, and the Space's blocks, on its Device's bus, where
// the daemon socket routes the os.system services to it. The Device's console
// is the one client: it stages each new release into the image store it
// alone writes, and boots the staged revision on trial.
package os_system_controller

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_server "github.com/s4wave/spacewave/db/block/rpc/server"
	"github.com/s4wave/spacewave/db/world"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	os_release "github.com/s4wave/spacewave/os/release"
	os_system "github.com/s4wave/spacewave/os/system"
	os_system_stager "github.com/s4wave/spacewave/os/system/stager"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = os_system.ConfigID

// Controller runs a placed os/system node on its Device's bus.
type Controller struct {
	// le is the log entry.
	le *logrus.Entry
	// b is the Device's bus, where the controller publishes its services.
	b bus.Bus
	// conf is the config.
	conf *os_system.Config
	// engine is the World engine holding the release.
	engine *world.BusEngine

	// status guards state and detail and wakes their watchers.
	status broadcast.Broadcast
	// state is the node's state.
	state s4wave_device.DeviceCapabilityState
	// detail describes state.
	detail string

	// reports guards revision and wakes its watchers.
	reports broadcast.Broadcast
	// revision is the console's last report of the Device's revisions, or
	// nil before its first. It outlives each engine, since the image store
	// does not change with the World.
	revision *os_system_stager.Revision

	// reboot guards currentReleaseSeqno, currentReleaseRoot, and
	// approvedRebootRoot, waking WatchRelease streams when reboot approval
	// changes. Only authoritative World observations (serve and RequestReboot)
	// update currentReleaseRoot; individual WatchRelease streams never mutate
	// shared state.
	reboot broadcast.Broadcast
	// currentReleaseSeqno is the highest World seqno recorded in
	// currentReleaseRoot so an older read never overwrites a newer release.
	currentReleaseSeqno uint64
	// currentReleaseRoot is the canonical root ref string of the authoritative
	// bound release, or empty when absent or unreadable.
	currentReleaseRoot string
	// approvedRebootRoot is the immutable candidate image root approved by
	// RequestReboot, or empty when no reboot is approved.
	approvedRebootRoot string
}

// NewController constructs a system controller.
func NewController(le *logrus.Entry, b bus.Bus, conf *os_system.Config) *Controller {
	return &Controller{
		le:     le,
		b:      b,
		conf:   conf,
		engine: world.NewBusEngine(nil, b, conf.GetEngineId()),
		state:  s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE,
		detail: "starting",
	}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "OS system controller")
}

// Execute serves the release and the Space's blocks for each engine serving
// the World, until the context ends.
func (c *Controller) Execute(ctx context.Context) error {
	c.engine.SetContext(ctx)
	return world.AccessEngine(ctx, c.engine, c.serve)
}

// serve publishes the services over eng until ctx ends, and shows the
// release as the node's status meanwhile. The services leave the bus with
// eng, and each open stream ends with them.
func (c *Controller) serve(ctx context.Context, eng world.Engine) error {
	// Read the Space's blocks still encoded, as the image store keeps them.
	cs, err := eng.BuildStorageCursor(ctx)
	if err != nil {
		return errors.Wrap(err, "build storage cursor")
	}
	defer cs.Release()
	store := block.NewReadOnlyStore(cs.GetBlockStore())

	// Register the services. Staging copies a whole image, so its reads are
	// background work.
	mux := srpc.NewMux()
	if err := os_system_stager.SRPCRegisterStager(mux, &stager{ctx: ctx, eng: eng, key: c.conf.GetObjectKey(), c: c}); err != nil {
		return err
	}
	blocks := block_rpc_server.NewBlockStoreWithPolicy(store, block_rpc_server.ReadPolicy{Background: true})
	if err := mux.Register(block_rpc.NewSRPCBlockStoreHandler(blocks, os_system_stager.BlocksServiceID)); err != nil {
		return err
	}

	// Reset the engine-scoped seqno floor and approval state before publishing
	// services on the bus so WatchRelease and RequestReboot never see prior
	// engine state and new approvals cannot be wiped by startup.
	c.resetEngineState()

	// Publish them on the bus for as long as eng serves.
	invoker := bifrost_rpc.NewInvokerController(c.le, c.b, c.GetControllerInfo(), mux, nil)
	release, err := c.b.AddController(ctx, invoker, nil)
	if err != nil {
		return err
	}
	defer release()

	// Follow the authoritative bound release object.
	return watchRelease(ctx, eng, c.conf.GetObjectKey(), func(seqno uint64, r *os_release.Release, err error) error {
		c.showRelease(seqno, r, err)
		return nil
	})
}

// resetEngineState clears engine-scoped release tracking when a new World
// engine begins serving.
func (c *Controller) resetEngineState() {
	// Reset seqno, current root, and approval under the reboot lock.
	l := c.reboot.Lock()
	defer l.Unlock()
	changed := c.approvedRebootRoot != ""
	c.currentReleaseSeqno = 0
	c.currentReleaseRoot = ""
	c.approvedRebootRoot = ""
	if changed {
		l.Broadcast()
	}
}

// showRelease shows the release r observed at seqno, or the error reading it.
func (c *Controller) showRelease(seqno uint64, r *os_release.Release, err error) {
	// Update the authoritative release root monotonically and clear any stale
	// reboot approval if the release changed or disappeared.
	if err == nil {
		c.setAuthoritativeRelease(seqno, releaseRootString(r))
	} else {
		c.setAuthoritativeRelease(seqno, "")
	}

	// Report pinned nodes directly without advertising staged releases.
	if c.isPinned() {
		c.setStatus(s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE, "pinned")
		return
	}

	// Show the image root of a readable release.
	if err == nil {
		image, ierr := r.Image()
		if ierr == nil {
			c.setStatus(s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE, "release "+image.GetRootRef().MarshalString())
			return
		}
		err = ierr
	}

	// Wait for a missing release, and reject any other release error.
	if errors.Is(err, world.ErrObjectNotFound) {
		c.setStatus(s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE, "waiting for a release")
		return
	}
	c.le.WithError(err).Warn("cannot read the release")
	c.setStatus(s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED, err.Error())
}

// GetNodeStatus returns the node's state and detail, and a channel closed at
// their next change.
func (c *Controller) GetNodeStatus() (s4wave_device.DeviceCapabilityState, string, <-chan struct{}) {
	l := c.status.Lock()
	defer l.Unlock()
	return c.state, c.detail, l.WaitCh()
}

// setStatus shows state and detail, waking the watchers when they change.
func (c *Controller) setStatus(state s4wave_device.DeviceCapabilityState, detail string) {
	// Store a changed status and wake its watchers. An unchanged status wakes
	// none.
	l := c.status.Lock()
	defer l.Unlock()
	if c.state == state && c.detail == detail {
		return
	}
	c.state, c.detail = state, detail
	l.Broadcast()
}

// setRevision stores the console's report, waking the watchers when it
// changes the revisions.
func (c *Controller) setRevision(r *os_system_stager.Revision) {
	// Clear any pending reboot approval once the Device enters Trial, or when
	// RolledBack / Accepted reports the exact approved root so a stale startup
	// report never clears a newer release's approval.
	switch r.GetUpdate().(type) {
	case *os_system_stager.Revision_Trial:
		c.clearApprovedReboot()
	case *os_system_stager.Revision_RolledBack:
		if failed := r.GetRolledBack().MarshalString(); failed != "" {
			c.clearApprovedRebootIfMatches(failed)
		}
	case nil:
		if accepted := r.GetAccepted().MarshalString(); accepted != "" {
			c.clearApprovedRebootIfMatches(accepted)
		}
	}

	// Store a changed report and wake its watchers.
	l := c.reports.Lock()
	defer l.Unlock()
	if c.revision.EqualVT(r) {
		return
	}
	c.revision = r
	l.Broadcast()
}

// clearApprovedReboot clears any active reboot approval and wakes watchers.
func (c *Controller) clearApprovedReboot() {
	// Drop any recorded approval root and broadcast if one was active.
	l := c.reboot.Lock()
	defer l.Unlock()
	if c.approvedRebootRoot == "" {
		return
	}
	c.approvedRebootRoot = ""
	l.Broadcast()
}

// clearApprovedRebootIfMatches clears approvedRebootRoot only when it matches
// root and wakes watchers.
func (c *Controller) clearApprovedRebootIfMatches(root string) {
	// Drop the approval only if it names root, preserving approvals for newer releases.
	l := c.reboot.Lock()
	defer l.Unlock()
	if c.approvedRebootRoot != root {
		return
	}
	c.approvedRebootRoot = ""
	l.Broadcast()
}

// setAuthoritativeRelease updates the controller's authoritative current
// release root when seqno is at least currentReleaseSeqno, clearing any prior
// approval whenever the release root changes or disappears.
func (c *Controller) setAuthoritativeRelease(seqno uint64, root string) {
	l := c.reboot.Lock()
	defer l.Unlock()
	c.applyAuthoritativeReleaseLocked(seqno, root, &l)
}

// applyAuthoritativeReleaseLocked updates currentReleaseRoot if seqno is not
// behind currentReleaseSeqno. The caller must hold c.reboot.
func (c *Controller) applyAuthoritativeReleaseLocked(seqno uint64, root string, l *broadcast.Locked) {
	// Ignore an out-of-order snapshot older than the last recorded seqno.
	if seqno < c.currentReleaseSeqno {
		return
	}
	c.currentReleaseSeqno = seqno
	if root == c.currentReleaseRoot {
		return
	}
	c.currentReleaseRoot = root
	if c.approvedRebootRoot != "" {
		c.approvedRebootRoot = ""
		l.Broadcast()
	}
}

// approveReboot atomically compares target against the authoritative release
// observed at seqno (advancing currentReleaseRoot when seqno is current) and
// records target as the sole approved reboot root. It refuses an empty target,
// a pinned policy, an absent release, or a root mismatch.
func (c *Controller) approveReboot(seqno uint64, observedRoot string, target *block.BlockRef) error {
	// Reject an empty candidate root or a pinned policy before acquiring state.
	if target.GetEmpty() {
		return errors.New("request reboot: target_root is required")
	}
	if c.isPinned() {
		return errors.New("request reboot: node reboot policy is pinned")
	}
	targetRoot := target.MarshalString()

	// Atomically reconcile observedRoot against any newer seqno and verify exact match.
	l := c.reboot.Lock()
	defer l.Unlock()
	c.applyAuthoritativeReleaseLocked(seqno, observedRoot, &l)
	if c.currentReleaseRoot == "" {
		return errors.New("request reboot: no active release")
	}
	if targetRoot != c.currentReleaseRoot {
		return errors.Errorf("request reboot: target_root %s does not match current release %s", targetRoot, c.currentReleaseRoot)
	}

	// Record the verified target root once and wake waiting WatchRelease streams.
	if c.approvedRebootRoot == targetRoot {
		return nil
	}
	c.approvedRebootRoot = targetRoot
	l.Broadcast()
	return nil
}

// rebootState returns whether the configured policy holds reboots, the
// immutable root currently approved for reboot (or empty), and a channel
// closed on the next change.
func (c *Controller) rebootState() (hold bool, approvedRoot string, ch <-chan struct{}) {
	// Derive hold from the configured policy and snapshot approvedRebootRoot.
	policy := c.conf.GetRebootPolicy()
	hold = policy == os_system.RebootPolicy_REBOOT_POLICY_MANUAL ||
		policy == os_system.RebootPolicy_REBOOT_POLICY_MAINTENANCE_WINDOW
	l := c.reboot.Lock()
	defer l.Unlock()
	return hold, c.approvedRebootRoot, l.WaitCh()
}

// isPinned reports whether the node's policy pins the currently accepted
// revision without staging newer releases.
func (c *Controller) isPinned() bool {
	return c.conf.GetRebootPolicy() == os_system.RebootPolicy_REBOOT_POLICY_PINNED
}

// getRevision returns the last report, or nil before the first report, and a
// channel closed at the next change.
func (c *Controller) getRevision() (*os_system_stager.Revision, <-chan struct{}) {
	l := c.reports.Lock()
	defer l.Unlock()
	return c.revision, l.WaitCh()
}

// HandleDirective resolves no directives. The services resolve through the
// invoker controller serve adds.
func (c *Controller) HandleDirective(context.Context, directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases the controller.
func (c *Controller) Close() error {
	return nil
}

// releaseRootString extracts the canonical root string from r, or empty if r
// is nil or unreadable.
func releaseRootString(r *os_release.Release) string {
	if r == nil {
		return ""
	}
	img, err := r.Image()
	if err != nil {
		return ""
	}
	return img.GetRootRef().MarshalString()
}

// _ is a type assertion
var (
	_ controller.Controller                = (*Controller)(nil)
	_ s4wave_flowgraph.FlowgraphNodeStatus = (*Controller)(nil)
)
