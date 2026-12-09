// Package wasmvm implements the GoScript-compatible wasm-vm SandboxRuntime
// adapter wrapping WasiVM and V86 WebAssembly virtual machine engines behind
// the unified forge/sandbox contract.
package wasmvm

import (
	"context"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

const (
	// EngineWasiVm selects the WasiVM WebAssembly virtual machine engine.
	EngineWasiVm = "wasivm"
	// EngineV86 selects the x86-32 v86 WebAssembly emulator engine.
	EngineV86 = "v86"
)

// EngineInstance describes one live WebAssembly VM instance hosted by an
// Engine.
type EngineInstance struct {
	// EngineName identifies the concrete engine ("wasivm" or "v86").
	EngineName string
	// SocketPath optionally records the host console or display bridge socket.
	SocketPath string
	// LogPath optionally records the retained serial or crash log path.
	LogPath string
	// Wait blocks until the instance exits or ctx is canceled.
	Wait func(ctx context.Context) (exitCode int, output string, err error)
}

// Engine is the pluggable seam through which a host runtime (browser WasiVM,
// browser v86, or native wazero) executes a WebAssembly VM under Runtime.
type Engine interface {
	// Start boots one WebAssembly VM instance for runtimeID and spec.
	Start(ctx context.Context, runtimeID string, spec *forge_sandbox.SandboxSpec, checkpointKey string) (*EngineInstance, error)
	// Stop terminates the running instance identified by runtimeID.
	Stop(ctx context.Context, runtimeID string) error
	// Attach opens a live terminal or display stream on runtimeID.
	Attach(ctx context.Context, runtimeID string, attachment *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error)
	// Snapshot captures the instance's writable overlay and optional VM state.
	Snapshot(ctx context.Context, runtimeID string) (overlayRef string, vmStateRef string, err error)
	// Alive reports whether runtimeID is currently running in this engine.
	Alive(ctx context.Context, runtimeID string) bool
}
