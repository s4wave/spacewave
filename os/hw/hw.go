// Package hw provides a lightweight registry for optional board and enclosure
// support modules compiled into spacewave-init via build tags.
package hw

import (
	"context"
	"sync"
)

// Module is an optional hardware support module (such as an enclosure fan or
// IR controller) linked into spacewave-init only when its build tag is enabled.
type Module interface {
	// Name returns the module's short identifier (for example "argon1").
	Name() string
	// Start probes for the hardware and, when present, manages it in the
	// background until ctx is cancelled. Start must not block boot.
	Start(ctx context.Context)
}

var (
	// registryMtx guards registeredModules.
	registryMtx sync.RWMutex
	// registeredModules holds hardware modules registered via init.
	registeredModules []Module
)

// Register adds m to the set of compiled-in hardware modules.
func Register(m Module) {
	if m == nil {
		return
	}
	registryMtx.Lock()
	registeredModules = append(registeredModules, m)
	registryMtx.Unlock()
}

// StartAll starts every registered hardware module asynchronously.
func StartAll(ctx context.Context) {
	// Snapshot the registered modules before invoking Start outside the lock.
	registryMtx.RLock()
	modules := append([]Module(nil), registeredModules...)
	registryMtx.RUnlock()

	// Start each compiled-in hardware module.
	for _, m := range modules {
		m.Start(ctx)
	}
}

// Registered returns the names of all compiled-in hardware modules.
func Registered() []string {
	// Copy the names of all registered modules under the read lock.
	registryMtx.RLock()
	defer registryMtx.RUnlock()
	names := make([]string, len(registeredModules))
	for i, m := range registeredModules {
		names[i] = m.Name()
	}
	return names
}
