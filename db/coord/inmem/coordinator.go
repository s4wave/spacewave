package inmem

import (
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/coord"
)

// Coordinator coordinates ObjectStore access within one process.
type Coordinator struct {
	// mu guards the fields below and every scopeState.
	mu sync.Mutex
	// scopes holds the scopes in use, and those with published state. A scope
	// absent from it is unlocked, at generation zero and has no root.
	scopes map[scopeKey]*scopeState
	// watchSeq is the id of the last watch.
	watchSeq uint64
}

// NewCoordinator builds an in-memory coordinator.
func NewCoordinator() *Coordinator {
	return &Coordinator{
		scopes: make(map[scopeKey]*scopeState),
	}
}

// Capability reports in-memory coordination support.
func (c *Coordinator) Capability(ctx context.Context, scope coord.Scope) (*coord.Capability, error) {
	// Reject canceled capability requests before reading shared state.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Snapshot the current scope generation under the coordinator lock.
	c.mu.Lock()
	var generation uint64
	if state := c.scopes[newScopeKey(scope)]; state != nil {
		generation = state.generation
	}
	c.mu.Unlock()

	return &coord.Capability{
		Supported:     true,
		Backend:       coord.BackendKindInMemory,
		VolumeID:      scope.VolumeID,
		ObjectStoreID: scope.ObjectStoreID,
		Generation:    generation,
		Generations:   scope.Key == "",
	}, nil
}

// Snapshot returns the latest in-memory generation and root.
func (c *Coordinator) Snapshot(ctx context.Context, scope coord.Scope) (*coord.Snapshot, error) {
	// Reject canceled or keyed snapshot requests before reading state.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.Key != "" {
		return nil, coord.ErrUnsupported
	}

	// Copy the scope snapshot while holding the state lock.
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.scopes[newScopeKey(scope)]
	if state == nil {
		state = &scopeState{}
	}
	return state.snapshot(scope), nil
}

// Watch returns coordination events after afterGeneration.
func (c *Coordinator) Watch(ctx context.Context, scope coord.Scope, afterGeneration uint64) (coord.Watch, error) {
	// Reject canceled or keyed watch requests before registering a watcher.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.Key != "" {
		return nil, coord.ErrUnsupported
	}

	// Register the watcher and replay a missed generation while locked.
	watch := &watch{
		c:     c,
		scope: scope,
		ch:    make(chan coord.Event, 16),
		done:  make(chan struct{}),
	}
	c.mu.Lock()
	c.watchSeq++
	watch.id = c.watchSeq
	state := c.getScopeLocked(scope)
	state.watchers[watch.id] = watch
	if state.generation > afterGeneration {
		watch.sendLocked(state.snapshotEvent(scope), state.root)
	}
	c.mu.Unlock()

	// Close the watcher when its request context ends.
	go func() {
		select {
		case <-ctx.Done():
			_ = watch.Close()
		case <-watch.done:
		}
	}()

	return watch, nil
}

// TryAcquireWriteLease attempts to acquire the logical write lease.
func (c *Coordinator) TryAcquireWriteLease(ctx context.Context, scope coord.Scope) (coord.WriteLease, bool, error) {
	// Validate the lease request before checking lock ownership.
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if scope.ObjectStoreID == "" && scope.Key == "" {
		return nil, false, coord.ErrScopeEmpty
	}

	// Publish contention or claim the scope lock atomically.
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.getScopeLocked(scope)
	if state.locked {
		state.publishLocked(coord.Event{
			ProcessID:     scope.ParticipantID,
			VolumeID:      scope.VolumeID,
			ObjectStoreID: scope.ObjectStoreID,
			Generation:    state.generation,
			WantLock:      true,
		})
		return nil, false, nil
	}

	// Grant the scope lock to a new write lease.
	return c.grantLocked(scope, state), true, nil
}

// WaitAcquireWriteLease waits until the logical write lease is available.
func (c *Coordinator) WaitAcquireWriteLease(ctx context.Context, scope coord.Scope) (coord.WriteLease, error) {
	// Validate the wait request before installing cancellation wakeups.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.ObjectStoreID == "" && scope.Key == "" {
		return nil, coord.ErrScopeEmpty
	}

	// Count this waiter, so the scope stays while it waits.
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.getScopeLocked(scope)
	state.waiters++
	defer func() {
		state.waiters--
		c.dropIdleLocked(scope, state)
	}()

	// Wake the condition wait when the context is canceled.
	cancelWake := context.AfterFunc(ctx, func() {
		c.mu.Lock()
		state.unlocked.Broadcast()
		c.mu.Unlock()
	})
	defer cancelWake()

	// Wait for the scope lock, asking each holder for it once, and recheck the
	// context after each wakeup.
	var asked uint64
	for state.locked {
		if asked != state.grants {
			asked = state.grants
			state.publishLocked(coord.Event{
				ProcessID:     scope.ParticipantID,
				VolumeID:      scope.VolumeID,
				ObjectStoreID: scope.ObjectStoreID,
				Generation:    state.generation,
				WantLock:      true,
			})
		}
		state.unlocked.Wait()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	// Grant the scope lock to a new write lease.
	return c.grantLocked(scope, state), nil
}

// grantLocked gives the unlocked scope to a new write lease.
func (c *Coordinator) grantLocked(scope coord.Scope, state *scopeState) *lease {
	state.locked = true
	state.grants++
	return &lease{c: c, scope: scope, state: state, done: make(chan struct{})}
}

// getScopeLocked returns the state of scope, adding it when absent. A caller
// that adds a scope locks it, watches it or waits on it, and calls
// dropIdleLocked when it stops.
func (c *Coordinator) getScopeLocked(scope coord.Scope) *scopeState {
	key := newScopeKey(scope)
	state := c.scopes[key]
	if state == nil {
		state = newScopeState(&c.mu)
		c.scopes[key] = state
	}
	return state
}

// dropIdleLocked forgets scope when nobody uses state and nothing was published
// to it, so that a new state equals it. Callers lock a scope per key, and the
// keys are unbounded. A published generation must never go back to zero, so a
// scope that has one stays.
func (c *Coordinator) dropIdleLocked(scope coord.Scope, state *scopeState) {
	if key := newScopeKey(scope); state.idle() && c.scopes[key] == state {
		delete(c.scopes, key)
	}
}

// _ is a type assertion
var _ coord.Coordinator = (*Coordinator)(nil)
