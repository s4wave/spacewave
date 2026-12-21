package resource_space

import (
	"context"
	"slices"
	"sync"

	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// SpaceServiceRegistrar registers additional Space-scoped StarPC services onto
// a SpaceResource mux during construction.
type SpaceServiceRegistrar func(r *SpaceResource, mux srpc.Mux) error

// spaceServiceRegistrarEntry pairs a registered callback with its removal ID.
type spaceServiceRegistrarEntry struct {
	id  uint64
	reg SpaceServiceRegistrar
}

// spaceServiceRegistry stores registered Space-scoped StarPC service callbacks.
type spaceServiceRegistry struct {
	mu      sync.RWMutex
	nextID  uint64
	entries []spaceServiceRegistrarEntry
}

// defaultSpaceServiceRegistry holds the process-wide Space service registrars.
var defaultSpaceServiceRegistry = &spaceServiceRegistry{}

// RegisterSpaceServiceRegistrar appends reg so every subsequently constructed
// SpaceResource registers its Space-scoped services on the Space mux. The
// returned function unregisters reg.
func RegisterSpaceServiceRegistrar(reg SpaceServiceRegistrar) func() {
	return defaultSpaceServiceRegistry.register(reg)
}

// registerSpaceServices runs every registered SpaceServiceRegistrar on mux.
func registerSpaceServices(r *SpaceResource, mux srpc.Mux) error {
	return defaultSpaceServiceRegistry.apply(r, mux)
}

// register appends reg under the registry lock and returns an unregister closure.
func (reg *spaceServiceRegistry) register(fn SpaceServiceRegistrar) func() {
	// Ignore nil registrars and return a no-op unregister closure.
	if fn == nil {
		return func() {}
	}

	// Append the registrar with a monotonic ID under the registry lock.
	reg.mu.Lock()
	reg.nextID++
	id := reg.nextID
	reg.entries = append(reg.entries, spaceServiceRegistrarEntry{
		id:  id,
		reg: fn,
	})
	reg.mu.Unlock()

	// Return an idempotent unregister function for tests and lifecycle teardown.
	return func() {
		reg.mu.Lock()
		defer reg.mu.Unlock()
		for i, entry := range reg.entries {
			if entry.id == id {
				reg.entries = append(reg.entries[:i], reg.entries[i+1:]...)
				return
			}
		}
	}
}

// apply copies the current registrars under read lock and invokes each on mux.
func (reg *spaceServiceRegistry) apply(r *SpaceResource, mux srpc.Mux) error {
	// Copy the current registrars before invoking them outside the lock.
	reg.mu.RLock()
	entries := append([]spaceServiceRegistrarEntry(nil), reg.entries...)
	reg.mu.RUnlock()

	// Register each Space-scoped service on the new SpaceResource mux.
	for _, entry := range entries {
		if err := entry.reg(r, mux); err != nil {
			r.Close()
			return err
		}
	}
	return nil
}

// OnClose registers fn to run when Close tears down this SpaceResource.
// Callbacks run once in reverse registration order; if Close has already run,
// fn runs immediately outside the lock.
func (r *SpaceResource) OnClose(fn func()) {
	// Ignore nil receivers or callbacks.
	if r == nil || fn == nil {
		return
	}

	// Append the hook under closeMu, or invoke it immediately if already closed.
	r.closeMu.Lock()
	alreadyClosed := r.closed
	if !alreadyClosed {
		r.closeHooks = append(r.closeHooks, fn)
	}
	r.closeMu.Unlock()
	if alreadyClosed {
		fn()
	}
}

// Close runs every teardown callback registered via OnClose in reverse order.
// It is idempotent and safe to call multiple times.
func (r *SpaceResource) Close() {
	// Ignore nil receivers.
	if r == nil {
		return
	}

	// Mark the resource closed and take ownership of all registered hooks once.
	r.closeMu.Lock()
	if r.closed {
		r.closeMu.Unlock()
		return
	}
	r.closed = true
	hooks := r.closeHooks
	r.closeHooks = nil
	r.closeMu.Unlock()

	// Invoke teardown callbacks in LIFO order outside closeMu.
	for _, hook := range slices.Backward(hooks) {
		hook()
	}
}

// GetBus returns the ControllerBus attached to this SpaceResource.
func (r *SpaceResource) GetBus() bus.Bus {
	return r.b
}

// GetLogger returns the logger attached to this SpaceResource.
func (r *SpaceResource) GetLogger() *logrus.Entry {
	return r.le
}

// GetSpaceID returns the mounted provider resource ID used by DevicePolicy.
func (r *SpaceResource) GetSpaceID() string {
	if r == nil || r.space == nil {
		return ""
	}
	return r.space.GetSharedObjectRef().GetProviderResourceRef().GetId()
}

// GetSessionPeerID returns the mounted session peer ID, or empty on read-only mounts.
func (r *SpaceResource) GetSessionPeerID() string {
	return r.sessionPeerID
}

// GetSharedObject returns the underlying Space SharedObject, or nil when absent.
func (r *SpaceResource) GetSharedObject() sobject.SharedObject {
	if r == nil || r.space == nil {
		return nil
	}
	return r.space.GetSharedObject()
}

// remoteCallerPeerID extracts the authenticated remote peer ID from ctx, or
// empty string for local in-process callers.
func remoteCallerPeerID(ctx context.Context) string {
	return strings.TrimSpace(objecttype.CallerFromContext(ctx).PeerID)
}

// lookupParticipantRole resolves the live Space role for peerID against state,
// failing closed when state or participant config is missing.
func lookupParticipantRole(
	ctx context.Context,
	state sobject.SharedObjectStateSnapshot,
	peerID string,
) (sobject.SOParticipantRole, error) {
	// Require live state and a registered participant entry for peerID.
	if state == nil {
		return sobject.SOParticipantRole_SOParticipantRole_UNKNOWN, errors.New("Space SharedObject state is unavailable")
	}
	participant, err := state.GetParticipantConfigForPeer(ctx, peerID)
	if err != nil {
		return sobject.SOParticipantRole_SOParticipantRole_UNKNOWN, errors.Wrap(err, "lookup Space participant role")
	}
	if participant == nil {
		return sobject.SOParticipantRole_SOParticipantRole_UNKNOWN, errors.Errorf("Space peer %s is not a registered participant", peerID)
	}
	return participant.GetRole(), nil
}

// CheckSpaceCaller enforces local plugin binding and, when ctx carries an
// authenticated remote caller peer, verifies that peer currently holds a
// readable role in this Space's live SharedObjectState.
func (r *SpaceResource) CheckSpaceCaller(ctx context.Context) error {
	// Enforce local plugin binding first so non-host plugins cannot escape Space scope.
	if err := r.checkSecretCaller(ctx); err != nil {
		return err
	}
	remotePeer := remoteCallerPeerID(ctx)
	if remotePeer == "" {
		return nil
	}

	// Load the live SharedObject state for this Space before checking remote membership.
	if r == nil || r.space == nil {
		return errors.New("Space resource is not mounted")
	}
	sharedObject := r.space.GetSharedObject()
	if sharedObject == nil {
		return errors.New("Space SharedObject is unavailable for remote caller verification")
	}
	state, err := sharedObject.GetSharedObjectState(ctx)
	if err != nil {
		return errors.Wrap(err, "read Space SharedObject state")
	}

	// Verify the authenticated remote peer currently holds a readable Space role.
	lookupPeer := remotePeer
	if r.sessionPeerID != "" && remotePeer == r.sessionPeerID && sharedObject.GetPeerID() != "" {
		lookupPeer = sharedObject.GetPeerID().String()
	}
	role, err := lookupParticipantRole(ctx, state, lookupPeer)
	if err != nil {
		return err
	}
	if !sobject.CanReadState(role) {
		return errors.Errorf("remote Space peer %s role %s cannot read", remotePeer, role.String())
	}
	return nil
}

// CheckSpaceWriter enforces Space caller authorization and verifies that this
// mounted Space holds writer or owner authority for mutations. When ctx carries
// an authenticated remote caller peer, both the remote caller and the local
// mounted Space session must currently hold WRITER or OWNER role.
func (r *SpaceResource) CheckSpaceWriter(ctx context.Context) (peer.ID, error) {
	// Enforce Space caller binding and a non-empty writable session peer ID.
	if r == nil || r.space == nil {
		return "", errors.New("Space resource is not mounted")
	}
	if err := r.checkSecretCaller(ctx); err != nil {
		return "", err
	}
	if r.sessionPeerID == "" {
		return "", errors.New("read-only Space mount has no writer session")
	}
	sessionPeer, err := peer.IDB58Decode(r.sessionPeerID)
	if err != nil {
		return "", errors.Wrap(err, "decode session peer id")
	}

	// Require a mounted SharedObject when verifying a remote caller.
	remotePeer := remoteCallerPeerID(ctx)
	sharedObject := r.space.GetSharedObject()
	if sharedObject == nil {
		if remotePeer != "" {
			return "", errors.New("Space SharedObject is unavailable for remote writer verification")
		}
		return sessionPeer, nil
	}

	// Verify the local mounted session holds WRITER or OWNER role in live state.
	localPeer := sharedObject.GetPeerID()
	if localPeer == "" {
		return "", errors.New("read-only Space SharedObject has no local peer")
	}
	state, serr := sharedObject.GetSharedObjectState(ctx)
	if serr != nil {
		return "", errors.Wrap(serr, "read Space SharedObject state")
	}
	localRole, err := lookupParticipantRole(ctx, state, localPeer.String())
	if err != nil {
		return "", err
	}
	if !isSpaceWriterRole(localRole) {
		return "", errors.Errorf("Space participant role %s cannot write", localRole.String())
	}

	// Also verify the remote caller holds WRITER or OWNER role to prevent confused-deputy writes.
	if remotePeer != "" {
		lookupPeer := remotePeer
		if remotePeer == r.sessionPeerID {
			lookupPeer = localPeer.String()
		}
		remoteRole, err := lookupParticipantRole(ctx, state, lookupPeer)
		if err != nil {
			return "", err
		}
		if !isSpaceWriterRole(remoteRole) {
			return "", errors.Errorf("remote Space peer %s role %s cannot write", remotePeer, remoteRole.String())
		}
	}
	return sessionPeer, nil
}

// isSpaceWriterRole reports whether role permits writing Space World operations.
func isSpaceWriterRole(role sobject.SOParticipantRole) bool {
	return role == sobject.SOParticipantRole_SOParticipantRole_WRITER ||
		role == sobject.SOParticipantRole_SOParticipantRole_OWNER
}
