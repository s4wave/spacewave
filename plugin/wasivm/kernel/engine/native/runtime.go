// Package native runs kernel guests on wazero.
package native

import (
	"context"
	"errors"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine"
)

// Runtime is a wazero runtime with threads enabled. Canceling the context of
// a running guest stops it, even while it computes.
type Runtime struct {
	// r is the wazero runtime.
	r wazero.Runtime
	// table maps each wazero module to its Instance.
	table *instanceTable

	// mu orders compilation and instantiation before Close: each holds the
	// read lock and Close the write lock. wazero checks for a closed runtime
	// only when a compile or instantiation starts, and one that finishes
	// after Close panics, so a process still exec'ing when its kernel shuts
	// down would crash the host.
	mu sync.RWMutex
	// closed is set by Close under the write lock.
	closed bool
}

// ErrClosed is returned by Compile and Instantiate after Close.
var ErrClosed = errors.New("runtime closed")

// open runs fn unless the runtime is closed, holding off Close until fn
// returns.
func (r *Runtime) open(fn func() error) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return ErrClosed
	}
	return fn()
}

// New creates a Runtime.
//
// DWARF is off. Every process exit panics through the guest, and wazero
// builds a stack trace for each panic that unwinds guest frames before the
// kernel sees the exit; with DWARF on, each frame's source line lookup scans
// the debug entries from the start. Traps still name each frame from the
// name section, without file and line, and compiled modules do not keep the
// DWARF sections in memory.
//
// cache, when not nil, holds compiled programs for every Runtime given it,
// and through its directory for later processes, so that a program compiles
// once rather than once per Runtime. The caller owns cache and closes it
// after every Runtime using it.
func New(ctx context.Context, cache wazero.CompilationCache) *Runtime {
	cfg := wazero.NewRuntimeConfig().
		WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesThreads).
		WithCloseOnContextDone(true).
		WithDebugInfoEnabled(false)
	if cache != nil {
		cfg = cfg.WithCompilationCache(cache)
	}
	return &Runtime{
		r:     wazero.NewRuntimeWithConfig(ctx, cfg),
		table: &instanceTable{},
	}
}

// Define provides fns to guests as the imports of module.
func (r *Runtime) Define(ctx context.Context, module string, fns map[string]engine.HostFunction) error {
	builder := r.r.NewHostModuleBuilder(module)
	for name, fn := range fns {
		builder.NewFunctionBuilder().
			WithGoModuleFunction(r.hostCall(fn.Call), fn.Params, fn.Results).
			Export(name)
	}
	_, err := builder.Instantiate(ctx)
	return err
}

// Compile compiles a WebAssembly binary into a reusable module.
func (r *Runtime) Compile(ctx context.Context, wasm []byte) (engine.Module, error) {
	var compiled wazero.CompiledModule
	err := r.open(func() error {
		var err error
		compiled, err = r.r.CompileModule(ctx, wasm)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &Module{r: r, compiled: compiled, table: r.table}, nil
}

// Snapshotter returns the snapshotter of the host call running under ctx, or
// nil when its guest is not transformed with Asyncify.
func (r *Runtime) Snapshotter(ctx context.Context) engine.Snapshotter {
	fr := frameOf(ctx)
	if fr == nil || !fr.suspendable() {
		return nil
	}
	return snapshotter{fr: fr}
}

// Suspender returns the suspender of the host call running under ctx, or nil
// when the call does not run directly in a task.
func (r *Runtime) Suspender(ctx context.Context) engine.Suspender {
	fr := frameOf(ctx)
	if fr == nil || !fr.task || !fr.suspendable() {
		return nil
	}
	return suspender{fr: fr}
}

// Close releases the runtime and every module it compiled. It waits for a
// compile or instantiation in progress; later ones return ErrClosed.
func (r *Runtime) Close(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return r.r.Close(ctx)
}

// hostCall adapts a kernel host function to wazero. wazero turns the panic
// of a failed host function into the error of the guest call.
func (r *Runtime) hostCall(fn hostFunc) api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		// Run the call in the guest's innermost frame.
		inst := r.table.get(mod)
		var err error
		if fr := inst.frame(); fr != nil {
			err = fr.hostCall(ctx, fn, stack)
		} else {
			err = fn(ctx, inst, stack)
		}
		if err != nil {
			panic(err)
		}
	}
}

// instanceTable maps each wazero module to its Instance, so a host call can
// find the instance that made it. Every host call reads it and only
// instantiation and Close write it, so it is a sync.Map, whose reads take no
// lock: a mutex here put one lock on a shared cache line into every host call
// of every guest process.
type instanceTable struct {
	// instances maps each wazero api.Module to its *Instance.
	instances sync.Map
}

// get returns the Instance of a wazero module, or nil when it has none. It
// takes no lock.
func (t *instanceTable) get(mod api.Module) *Instance {
	inst, _ := t.instances.Load(mod)
	i, _ := inst.(*Instance)
	return i
}

// add records the Instance of a wazero module.
func (t *instanceTable) add(mod api.Module, inst *Instance) {
	t.instances.Store(mod, inst)
}

// remove forgets the Instance of a wazero module.
func (t *instanceTable) remove(mod api.Module) {
	t.instances.Delete(mod)
}

// _ is a type assertion
var (
	_ engine.Runtime        = (*Runtime)(nil)
	_ engine.SuspendRuntime = (*Runtime)(nil)
)
