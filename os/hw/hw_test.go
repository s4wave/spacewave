package hw

import (
	"context"
	"testing"
)

type stubModule struct {
	name    string
	started bool
}

func (m *stubModule) Name() string          { return m.name }
func (m *stubModule) Start(context.Context) { m.started = true }

func TestRegistryStartAll(t *testing.T) {
	// Save and restore global registry state so tests stay isolated.
	registryMtx.Lock()
	prev := registeredModules
	registeredModules = nil
	registryMtx.Unlock()
	t.Cleanup(func() {
		registryMtx.Lock()
		registeredModules = prev
		registryMtx.Unlock()
	})

	mod := &stubModule{name: "stub"}
	Register(mod)
	if names := Registered(); len(names) != 1 || names[0] != "stub" {
		t.Fatalf("Registered() = %v, want [stub]", names)
	}
	StartAll(t.Context())
	if !mod.started {
		t.Fatal("StartAll did not start registered module")
	}
}
