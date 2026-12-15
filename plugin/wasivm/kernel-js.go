//go:build js

package wasivm_plugin

import (
	"context"

	"github.com/sirupsen/logrus"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine"
	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine/browser"
)

// compileCache is always nil in the browser, which compiles through its own
// WebAssembly API.
type compileCache = any

// newRuntime creates the engine that runs the guests, the browser's
// WebAssembly API.
func newRuntime(context.Context, compileCache) engine.Runtime {
	return browser.New()
}

// openHostCompileCache returns nil: the browser keeps no compile cache.
func openHostCompileCache(*logrus.Entry) (compileCache, func()) {
	return nil, nil
}
