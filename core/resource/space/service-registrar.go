package resource_space

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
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
	for i := len(hooks) - 1; i >= 0; i-- {
		hooks[i]()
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

// CheckSpaceCaller enforces that ctx belongs either to a host-set caller or to
// a plugin explicitly bound to this Space.
func (r *SpaceResource) CheckSpaceCaller(ctx context.Context) error {
	return r.checkSecretCaller(ctx)
}

// CheckSpaceWriter enforces Space caller authorization and verifies that this
// mounted Space holds writer or owner authority for mutations.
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

	// Verify the Space participant config permits writing when a SharedObject is mounted.
	sharedObject := r.space.GetSharedObject()
	if sharedObject != nil {
		callerPeer := sharedObject.GetPeerID()
		if callerPeer == "" {
			return "", errors.New("read-only Space SharedObject has no local peer")
		}
		state, serr := sharedObject.GetSharedObjectState(ctx)
		if serr != nil {
			return "", errors.Wrap(serr, "read Space SharedObject state")
		}
		if state == nil {
			return "", errors.New("Space SharedObject state is unavailable")
		}
		participant, perr := state.GetParticipantConfigForPeer(ctx, callerPeer.String())
		if perr != nil {
			return "", errors.Wrap(perr, "lookup Space participant role")
		}
		if participant == nil {
			return "", errors.Errorf("Space peer %s is not a registered participant", callerPeer.String())
		}
		role := participant.GetRole()
		if role != sobject.SOParticipantRole_SOParticipantRole_WRITER &&
			role != sobject.SOParticipantRole_SOParticipantRole_OWNER {
			return "", errors.Errorf("Space participant role %s cannot write", role.String())
		}
	}
	return sessionPeer, nil
}
