package native

import (
	"context"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine"
)

// Module is a compiled wazero module.
type Module struct {
	// r is the runtime that compiled it.
	r *Runtime
	// compiled is the wazero module.
	compiled wazero.CompiledModule
	// table records the instances of the runtime.
	table *instanceTable
}

// Instantiate creates an instance of the module named name. The kernel calls
// the guest's entry itself, so instantiation starts nothing.
func (m *Module) Instantiate(ctx context.Context, name string) (engine.Instance, error) {
	// Instantiate the guest without running its start functions.
	cfg := wazero.NewModuleConfig().WithName(name).WithStartFunctions()
	var mod api.Module
	err := m.r.open(func() error {
		var err error
		mod, err = m.r.r.InstantiateModule(ctx, m.compiled, cfg)
		return err
	})
	if err != nil {
		return nil, err
	}

	// Reserve the unwind region and record the instance for its host calls.
	unwinder, err := attachUnwinder(mod)
	if err != nil {
		_ = mod.Close(ctx)
		return nil, err
	}
	inst := &Instance{mod: mod, table: m.table, calls: &callStack{unwinder: unwinder}}
	m.table.add(mod, inst)
	return inst, nil
}

// Close releases the compiled module.
func (m *Module) Close(ctx context.Context) error {
	return m.compiled.Close(ctx)
}

// _ is a type assertion
var _ engine.Module = (*Module)(nil)
