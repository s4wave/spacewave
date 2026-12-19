package os_sources

import (
	"context"
	"time"
)

// ResolveRequest carries provider-independent target constraints alongside
// provider-specific pinned inputs.
type ResolveRequest struct {
	// EntryLevel selects Buildroot, SkiffOS, or Spacewave OS entry semantics.
	EntryLevel EntryLevel
	// Profile defines the target machine arch, ABI, boot protocol, drivers, and
	// output ownership rules.
	Profile *TargetProfile
	// OwnedOutputs lists the output roles requested from this provider.
	OwnedOutputs []OutputRole
	// Verifier performs cryptographic signature verification against pinned keys.
	Verifier TrustVerifier
	// Now overrides the UTC verification timestamp when non-zero.
	Now time.Time
	// Config holds the provider-specific typed input struct.
	Config any
}

// SandboxExecutor runs a validated SandboxStageRequest inside a real Forge
// Sandbox (bwrap or stronger) and returns a streaming StageTreeHandle referencing
// the published UnixFS output tree without buffering its files in memory.
type SandboxExecutor interface {
	// RunStage executes req inside a validated Forge Sandbox and returns a
	// streaming handle over the declared /tmp/out/<tree> UnixFS output tree.
	RunStage(ctx context.Context, req *SandboxStageRequest) (*StageTreeHandle, error)
}

// Provider is the unified typed contract implemented by Buildroot, SkiffOS,
// Debian APT, Gentoo, and Arch system source adapters.
type Provider interface {
	// Kind returns the canonical ProviderKind identifier.
	Kind() ProviderKind
	// SupportedRoles returns the OutputRoles this provider can supply.
	SupportedRoles() []OutputRole
	// CanSupplyBoardAdapter reports whether this provider can own board adapter
	// outputs (bootloader, firmware, device_trees, initramfs_inputs).
	CanSupplyBoardAdapter() bool
	// Resolve verifies pins and cryptographic trust and produces a deterministic
	// LockedPlan without mutating any machine or host filesystem.
	Resolve(ctx context.Context, req *ResolveRequest) (*LockedPlan, error)
	// StagePlan verifies plan, stages its packages inside a disposable isolated
	// sandbox environment, imports outputs into UnixFS, and returns verified
	// StagedOutputs ready for AssembleHandoff.
	StagePlan(ctx context.Context, plan *LockedPlan, sctx *StageContext) ([]*StagedOutput, error)
}
