//go:build !js

package wasivm_plugin

import (
	"context"

	"github.com/tetratelabs/wazero"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine"
	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine/native"
)

// compileCache keeps compiled guest programs across runtimes, nil for none.
type compileCache = wazero.CompilationCache

// newRuntime creates the engine that runs the guests, wazero natively,
// compiling through cache when it is not nil.
func newRuntime(ctx context.Context, cache compileCache) engine.Runtime {
	return native.New(ctx, cache)
}
