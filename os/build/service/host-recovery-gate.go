package os_build_service

import (
	"strings"
	"sync"
)

// hostSpaceKey identifies one mounted parent Space and local host peer pair.
type hostSpaceKey struct {
	// parentSpaceID is the parent Space ID.
	parentSpaceID string
	// hostPeerID is the local writable session peer ID.
	hostPeerID string
}

// hostRunKey identifies one live in-process OS build run inside a parent Space.
type hostRunKey struct {
	// parentSpaceID is the parent Space ID.
	parentSpaceID string
	// runID is the build run ULID.
	runID string
}

// hostOpKey identifies one in-flight BuildOperation inside a parent Space.
type hostOpKey struct {
	// parentSpaceID is the parent Space ID.
	parentSpaceID string
	// opKey is the parent World BuildOperation object key.
	opKey string
}

// hostRecoveryGate coordinates writable SpaceResource mounts and active
// in-process run and operation ownership so startup recovery runs only on the
// 0 -> 1 writable mount transition and concurrent mounts never clobber live work.
type hostRecoveryGate struct {
	// mu protects liveMounts, activeRuns, and activeOps.
	mu sync.Mutex
	// liveMounts counts live writable OSBuildService mounts per (parentSpaceID, hostPeerID).
	liveMounts map[hostSpaceKey]int
	// activeRuns counts live in-process managedRun workers per (parentSpaceID, runID).
	activeRuns map[hostRunKey]int
	// activeOps counts in-flight SubmitPlanBuild/SubmitStartBuild operations per (parentSpaceID, opKey).
	activeOps map[hostOpKey]int
}

// defaultHostRecoveryGate is the process-scoped recovery and active-run gate.
var defaultHostRecoveryGate = newHostRecoveryGate()

// newHostRecoveryGate constructs an empty hostRecoveryGate.
func newHostRecoveryGate() *hostRecoveryGate {
	return &hostRecoveryGate{
		liveMounts: make(map[hostSpaceKey]int),
		activeRuns: make(map[hostRunKey]int),
		activeOps:  make(map[hostOpKey]int),
	}
}

// acquireMount records one live writable mount for (parentSpaceID, hostPeerID)
// and reports whether it is the first live mount (0 -> 1) along with an
// idempotent release callback.
func (g *hostRecoveryGate) acquireMount(parentSpaceID, hostPeerID string) (bool, func()) {
	// Normalize identifiers and skip tracking when either side is empty.
	key := hostSpaceKey{
		parentSpaceID: strings.TrimSpace(parentSpaceID),
		hostPeerID:    strings.TrimSpace(hostPeerID),
	}
	if key.parentSpaceID == "" || key.hostPeerID == "" {
		return false, func() {}
	}

	// Increment the live writable mount count under mu.
	g.mu.Lock()
	g.liveMounts[key]++
	isFirst := g.liveMounts[key] == 1
	g.mu.Unlock()

	// Return an idempotent release closure that decrements on close.
	var once sync.Once
	release := func() {
		once.Do(func() {
			g.mu.Lock()
			if cur := g.liveMounts[key]; cur <= 1 {
				delete(g.liveMounts, key)
			} else {
				g.liveMounts[key] = cur - 1
			}
			g.mu.Unlock()
		})
	}
	return isFirst, release
}

// registerActiveRun marks (parentSpaceID, runID) as actively owned in this process.
func (g *hostRecoveryGate) registerActiveRun(parentSpaceID, runID string) {
	// Normalize identifiers and increment the live run count under mu.
	key := hostRunKey{
		parentSpaceID: strings.TrimSpace(parentSpaceID),
		runID:         strings.TrimSpace(runID),
	}
	if key.parentSpaceID == "" || key.runID == "" {
		return
	}
	g.mu.Lock()
	g.activeRuns[key]++
	g.mu.Unlock()
}

// unregisterActiveRun releases one in-process active ownership claim for (parentSpaceID, runID).
func (g *hostRecoveryGate) unregisterActiveRun(parentSpaceID, runID string) {
	// Normalize identifiers and decrement or delete the live run count under mu.
	key := hostRunKey{
		parentSpaceID: strings.TrimSpace(parentSpaceID),
		runID:         strings.TrimSpace(runID),
	}
	if key.parentSpaceID == "" || key.runID == "" {
		return
	}
	g.mu.Lock()
	if cur := g.activeRuns[key]; cur <= 1 {
		delete(g.activeRuns, key)
	} else {
		g.activeRuns[key] = cur - 1
	}
	g.mu.Unlock()
}

// isRunActive reports whether any live OSBuildService in this process owns runID.
func (g *hostRecoveryGate) isRunActive(parentSpaceID, runID string) bool {
	// Check whether any in-process OSBuildService currently holds runID.
	key := hostRunKey{
		parentSpaceID: strings.TrimSpace(parentSpaceID),
		runID:         strings.TrimSpace(runID),
	}
	if key.parentSpaceID == "" || key.runID == "" {
		return false
	}
	g.mu.Lock()
	active := g.activeRuns[key] > 0
	g.mu.Unlock()
	return active
}

// registerActiveOp marks (parentSpaceID, opKey) as in flight in this process.
func (g *hostRecoveryGate) registerActiveOp(parentSpaceID, opKey string) {
	// Normalize identifiers and increment the in-flight operation count under mu.
	key := hostOpKey{
		parentSpaceID: strings.TrimSpace(parentSpaceID),
		opKey:         strings.TrimSpace(opKey),
	}
	if key.parentSpaceID == "" || key.opKey == "" {
		return
	}
	g.mu.Lock()
	g.activeOps[key]++
	g.mu.Unlock()
}

// unregisterActiveOp releases one in-flight operation claim for (parentSpaceID, opKey).
func (g *hostRecoveryGate) unregisterActiveOp(parentSpaceID, opKey string) {
	// Normalize identifiers and decrement or delete the in-flight operation count under mu.
	key := hostOpKey{
		parentSpaceID: strings.TrimSpace(parentSpaceID),
		opKey:         strings.TrimSpace(opKey),
	}
	if key.parentSpaceID == "" || key.opKey == "" {
		return
	}
	g.mu.Lock()
	if cur := g.activeOps[key]; cur <= 1 {
		delete(g.activeOps, key)
	} else {
		g.activeOps[key] = cur - 1
	}
	g.mu.Unlock()
}

// isOpActive reports whether any live OSBuildService in this process has opKey in flight.
func (g *hostRecoveryGate) isOpActive(parentSpaceID, opKey string) bool {
	// Check whether any in-process OSBuildService currently holds opKey in flight.
	key := hostOpKey{
		parentSpaceID: strings.TrimSpace(parentSpaceID),
		opKey:         strings.TrimSpace(opKey),
	}
	if key.parentSpaceID == "" || key.opKey == "" {
		return false
	}
	g.mu.Lock()
	active := g.activeOps[key] > 0
	g.mu.Unlock()
	return active
}
