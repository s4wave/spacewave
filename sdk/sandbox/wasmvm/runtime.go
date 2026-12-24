package wasmvm

import (
	"context"
	"maps"
	"strings"
	"sync"

	"github.com/pkg/errors"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// AbiVersion identifies the checkpoint ABI compatibility version enforced by
// the wasm-vm adapter during Restore.
const AbiVersion = "wasm-vm-v1"

// activeRuntime tracks the selected Engine and identity for a running wasm-vm
// sandbox instance.
type activeRuntime struct {
	// engineName identifies which engine ("wasivm" or "v86") owns this runtime.
	engineName string
	// engine is the concrete Engine hosting this instance.
	engine Engine
	// reservationKey is the Forge Reservation object key backing this run.
	reservationKey string
	// executionKey is the Execution or standing node holder key.
	executionKey string
	// generation is the fenced Reservation generation.
	generation uint64
	// identity is the persisted BackendRuntimeIdentity returned from Start.
	identity *forge_runtime.BackendRuntimeIdentity
}

// Runtime implements forge_sandbox.SandboxRuntime for the wasm-vm backend,
// routing workloads to the configured WasiVM or V86 WebAssembly engine.
type Runtime struct {
	// engines maps canonical engine names ("wasivm", "v86") to implementations.
	engines map[string]Engine
	// mu guards active.
	mu sync.Mutex
	// active maps runtimeID to its running engine handle.
	active map[string]*activeRuntime
}

// NewRuntime constructs a wasm-vm SandboxRuntime backed by the supplied engine
// map. When engines is empty, default in-memory WasiVM and V86 engines are
// installed.
func NewRuntime(engines map[string]Engine) *Runtime {
	resolved := make(map[string]Engine, max(len(engines), 2))
	if len(engines) == 0 {
		resolved[EngineWasiVm] = NewMemoryEngine(EngineWasiVm)
		resolved[EngineV86] = NewMemoryEngine(EngineV86)
	} else {
		maps.Copy(resolved, engines)
	}
	return &Runtime{
		engines: resolved,
		active:  make(map[string]*activeRuntime),
	}
}

// NewDefaultRuntime constructs a wasm-vm SandboxRuntime with default WasiVM
// and V86 engines.
func NewDefaultRuntime() *Runtime {
	return NewRuntime(nil)
}

// Capabilities advertises the wasm-vm isolation floor, supported network
// modes, checkpoint support, and ABI version.
func (r *Runtime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:               forge_sandbox.BackendWasmVm,
		IsolationFloor:          forge_sandbox.IsolationFloor_ISOLATION_FLOOR_WASM_VM,
		SupportsGuiWayland:      true,
		SupportsSnapshotRestore: true,
		SupportsKvmNested:       false,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		},
		AbiVersion: AbiVersion,
	}, nil
}

// Start launches one wasm-vm sandbox instance on the selected WasiVM or V86
// engine and returns its persisted BackendRuntimeIdentity and waiter.
func (r *Runtime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	return r.startWithCheckpoint(ctx, req, "")
}

// Stop terminates the wasm-vm instance and returns a CleanupReceipt confirming
// RuntimeStopped before Forge releases capacity.
func (r *Runtime) Stop(ctx context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Look up the active runtime entry while keeping it registered until the
	// engine confirms termination so a failed Stop can be retried cleanly.
	r.mu.Lock()
	entry, ok := r.active[runtimeID]
	r.mu.Unlock()
	if !ok {
		return nil, forge_sandbox.ErrRuntimeNotFound
	}

	// Stop the underlying engine instance before removing it from active.
	if err := entry.engine.Stop(ctx, runtimeID); err != nil && !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
		return nil, err
	}
	r.mu.Lock()
	if current, exists := r.active[runtimeID]; exists && current == entry {
		delete(r.active, runtimeID)
	}
	r.mu.Unlock()
	return &forge_runtime.CleanupReceipt{
		ReservationObjectKey: entry.reservationKey,
		ExecutionObjectKey:   entry.executionKey,
		RuntimeIdentity:      runtimeID,
		Generation:           entry.generation,
		RuntimeStopped:       true,
	}, nil
}

// Attach opens a live terminal or display stream on a running wasm-vm sandbox.
func (r *Runtime) Attach(
	ctx context.Context,
	runtimeID string,
	attachment *forge_sandbox.Attachment,
) (*forge_sandbox.AttachSession, error) {
	// Require a valid attachment kind and an active runtime entry.
	if attachment == nil || attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_UNKNOWN {
		return nil, errors.New("wasm-vm: attachment kind is required")
	}
	if attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "wasm-vm does not supervise commands")
	}
	r.mu.Lock()
	entry, ok := r.active[runtimeID]
	r.mu.Unlock()
	if !ok {
		return nil, forge_sandbox.ErrRuntimeNotFound
	}
	return entry.engine.Attach(ctx, runtimeID, attachment)
}

// Snapshot captures the active wasm-vm instance's overlay and VM state refs.
func (r *Runtime) Snapshot(ctx context.Context, runtimeID string) (*forge_sandbox.SnapshotResult, error) {
	// Look up the active engine hosting runtimeID.
	r.mu.Lock()
	entry, ok := r.active[runtimeID]
	r.mu.Unlock()
	if !ok {
		return nil, forge_sandbox.ErrRuntimeNotFound
	}

	// Delegate snapshot capture to the engine and stamp the wasm-vm ABI version.
	overlayRef, vmStateRef, err := entry.engine.Snapshot(ctx, runtimeID)
	if err != nil {
		return nil, err
	}
	return &forge_sandbox.SnapshotResult{
		BackendID:      forge_sandbox.BackendWasmVm,
		AbiVersion:     AbiVersion,
		OverlayRootRef: overlayRef,
		VmStateRef:     vmStateRef,
	}, nil
}

// Restore launches a wasm-vm sandbox from a checkpoint after enforcing strict
// ABI version compatibility unless DiskOnlyColdBoot is explicitly requested.
func (r *Runtime) Restore(ctx context.Context, req *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	// Validate the restore request and enforce the ABI compatibility fence.
	if req == nil || req.Start == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if req.CheckpointKey == "" {
		return nil, errors.New("wasm-vm: checkpoint key is required for restore")
	}
	if req.ExpectedAbiVersion != "" && req.ExpectedAbiVersion != AbiVersion && !req.DiskOnlyColdBoot {
		return nil, errors.Wrapf(
			forge_sandbox.ErrAbiMismatch,
			"checkpoint abi %q != host wasm-vm abi %q",
			req.ExpectedAbiVersion,
			AbiVersion,
		)
	}
	return r.startWithCheckpoint(ctx, req.Start, req.CheckpointKey)
}

// Reconcile checks whether a persisted BackendRuntimeIdentity is still running
// in this wasm-vm Runtime and returns a CleanupReceipt when it is gone.
func (r *Runtime) Reconcile(
	ctx context.Context,
	identity *forge_runtime.BackendRuntimeIdentity,
) (*forge_sandbox.ReconcileResult, error) {
	// Require a persisted runtime identity before probing active instances.
	if identity == nil || identity.GetId() == "" {
		return nil, forge_sandbox.ErrRuntimeNotFound
	}
	runtimeID := identity.GetId()
	r.mu.Lock()
	entry, ok := r.active[runtimeID]
	r.mu.Unlock()
	if ok && entry.engine.Alive(ctx, runtimeID) {
		return &forge_sandbox.ReconcileResult{Running: true}, nil
	}

	// Report the runtime stopped with a confirmed CleanupReceipt.
	return &forge_sandbox.ReconcileResult{
		Running: false,
		Cleanup: &forge_runtime.CleanupReceipt{
			RuntimeIdentity: runtimeID,
			RuntimeStopped:  true,
		},
	}, nil
}

// startWithCheckpoint validates req, selects the configured WasiVM or V86
// engine, launches the instance, and records its runtime identity.
func (r *Runtime) startWithCheckpoint(
	ctx context.Context,
	req *forge_sandbox.StartRequest,
	checkpointKey string,
) (*forge_sandbox.StartResult, error) {
	// Validate the request, spec, isolation floor, and network mode.
	if req == nil || req.Spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if req.RuntimeID == "" {
		return nil, errors.New("wasm-vm: runtime id is required")
	}
	if err := req.Spec.Validate(); err != nil {
		return nil, err
	}
	caps, err := r.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if err := forge_sandbox.ValidateBackendCapabilities(req.Spec, caps); err != nil {
		return nil, err
	}

	// Resolve the requested WebAssembly engine ("wasivm" default, or "v86").
	engineName := EngineWasiVm
	if cfg := req.Spec.GetWasmVm(); cfg != nil && strings.TrimSpace(cfg.GetEngine()) != "" {
		engineName = strings.ToLower(strings.TrimSpace(cfg.GetEngine()))
	}
	engine, ok := r.engines[engineName]
	if !ok {
		return nil, errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "unknown wasm-vm engine %q", engineName)
	}

	// Start the engine instance and persist its runtime identity.
	inst, err := engine.Start(ctx, req.RuntimeID, req.Spec, checkpointKey)
	if err != nil {
		return nil, err
	}
	identity := &forge_runtime.BackendRuntimeIdentity{
		Backend:            forge_sandbox.BackendWasmVm,
		Id:                 req.RuntimeID,
		StopTimeoutSeconds: req.Spec.GetStopTimeoutSeconds(),
	}
	r.mu.Lock()
	r.active[req.RuntimeID] = &activeRuntime{
		engineName:     engineName,
		engine:         engine,
		reservationKey: req.ReservationObjectKey,
		executionKey:   req.ExecutionObjectKey,
		generation:     req.Generation,
		identity:       identity,
	}
	r.mu.Unlock()
	return &forge_sandbox.StartResult{
		Identity: identity,
		Wait:     inst.Wait,
	}, nil
}

// _ is a type assertion.
var _ forge_sandbox.SandboxRuntime = (*Runtime)(nil)
