package wasmvm

import (
	"context"
	"io"
	"sync"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// memoryInstance tracks one live instance inside MemoryEngine.
type memoryInstance struct {
	// done is closed when Stop terminates the instance.
	done chan struct{}
	// engineName records which engine identifier started this instance.
	engineName string
	// spec is the SandboxSpec passed to Start.
	spec *forge_sandbox.SandboxSpec
	// checkpointKey records the restored checkpoint key, if any.
	checkpointKey string
}

// MemoryEngine is a GoScript-compatible in-memory Engine implementation for
// testing and embedded browser/headless hosts.
type MemoryEngine struct {
	// name is the engine identifier ("wasivm" or "v86").
	name string
	// mu guards instances.
	mu sync.Mutex
	// instances tracks active instances by runtimeID.
	instances map[string]*memoryInstance
}

// NewMemoryEngine constructs an in-memory Engine with the given engine name.
func NewMemoryEngine(name string) *MemoryEngine {
	if name == "" {
		name = EngineWasiVm
	}
	return &MemoryEngine{
		name:      name,
		instances: make(map[string]*memoryInstance),
	}
}

// Start registers an active in-memory VM instance until Stop or cancellation.
func (e *MemoryEngine) Start(
	_ context.Context,
	runtimeID string,
	spec *forge_sandbox.SandboxSpec,
	checkpointKey string,
) (*EngineInstance, error) {
	// Reject duplicate runtime IDs under the engine lock.
	e.mu.Lock()
	if _, exists := e.instances[runtimeID]; exists {
		e.mu.Unlock()
		return nil, errors.Errorf("wasm-vm engine %s: runtime %q already running", e.name, runtimeID)
	}
	inst := &memoryInstance{
		done:          make(chan struct{}),
		engineName:    e.name,
		spec:          spec,
		checkpointKey: checkpointKey,
	}
	e.instances[runtimeID] = inst
	e.mu.Unlock()

	// Return a handle whose Wait unblocks on Stop or context cancellation.
	return &EngineInstance{
		EngineName: e.name,
		Wait: func(ctx context.Context) (int, string, error) {
			select {
			case <-inst.done:
				return 0, "", nil
			case <-ctx.Done():
				return 0, "", ctx.Err()
			}
		},
	}, nil
}

// Stop terminates the in-memory VM instance and unblocks its waiter.
func (e *MemoryEngine) Stop(_ context.Context, runtimeID string) error {
	// Remove the active instance and signal its waiter under the lock.
	e.mu.Lock()
	inst, ok := e.instances[runtimeID]
	if ok {
		delete(e.instances, runtimeID)
		close(inst.done)
	}
	e.mu.Unlock()
	if !ok {
		return forge_sandbox.ErrRuntimeNotFound
	}
	return nil
}

// Attach opens an in-memory bidirectional pipe for terminal or display I/O.
func (e *MemoryEngine) Attach(
	_ context.Context,
	runtimeID string,
	attachment *forge_sandbox.Attachment,
) (*forge_sandbox.AttachSession, error) {
	// Verify the target instance is live before opening a pipe.
	e.mu.Lock()
	_, ok := e.instances[runtimeID]
	e.mu.Unlock()
	if !ok {
		return nil, forge_sandbox.ErrRuntimeNotFound
	}

	// Connect an in-memory pipe for bidirectional attachment I/O.
	pr, pw := io.Pipe()
	return &forge_sandbox.AttachSession{
		Kind:   attachment.GetKind(),
		Stream: &pipeReadWriteCloser{r: pr, w: pw},
	}, nil
}

// Snapshot returns deterministic overlay and VM state references for the
// active in-memory instance.
func (e *MemoryEngine) Snapshot(_ context.Context, runtimeID string) (string, string, error) {
	// Verify the instance is still live before synthesizing snapshot refs.
	e.mu.Lock()
	_, ok := e.instances[runtimeID]
	e.mu.Unlock()
	if !ok {
		return "", "", forge_sandbox.ErrRuntimeNotFound
	}
	return "wasmvm-overlay://" + e.name + "/" + runtimeID, "wasmvm-state://" + e.name + "/" + runtimeID, nil
}

// Alive reports whether runtimeID is active in this MemoryEngine.
func (e *MemoryEngine) Alive(_ context.Context, runtimeID string) bool {
	e.mu.Lock()
	_, ok := e.instances[runtimeID]
	e.mu.Unlock()
	return ok
}

// pipeReadWriteCloser adapts a pair of io.Pipe endpoints into a single
// io.ReadWriteCloser for in-memory Attach sessions.
type pipeReadWriteCloser struct {
	// r is the readable pipe end.
	r *io.PipeReader
	// w is the writable pipe end.
	w *io.PipeWriter
}

// Read reads bytes from the pipe.
func (p *pipeReadWriteCloser) Read(b []byte) (int, error) {
	return p.r.Read(b)
}

// Write writes bytes to the pipe.
func (p *pipeReadWriteCloser) Write(b []byte) (int, error) {
	return p.w.Write(b)
}

// Close closes both ends of the pipe.
func (p *pipeReadWriteCloser) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

// _ is a type assertion.
var _ Engine = (*MemoryEngine)(nil)
