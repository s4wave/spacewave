package os_sources

import (
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// StageContext supplies the Space World, sandbox runner, staging mode, size
// limits, and timestamp needed to execute reproducible staging into UnixFS.
type StageContext struct {
	// Engine commits writable Space World transactions for staged UnixFS trees.
	Engine world.Engine
	// WorldState holds the Space World storing staged UnixFS trees.
	WorldState world.WorldState
	// SpaceID identifies the Space requesting Forge Sandbox execution.
	SpaceID string
	// Profile defines the target compatibility and immutable-root policy.
	Profile *TargetProfile
	// Verifier verifies package and metadata signatures during staging.
	Verifier TrustVerifier
	// SandboxRunner executes validated Forge Sandbox targets on a live Linux
	// bwrap Worker. Required in production (StageModeSandbox).
	SandboxRunner SandboxExecutor
	// Mode selects production sandbox staging (StageModeSandbox, default) or
	// explicit hermetic unit-test staging (StageModeFixtureOnly).
	Mode StageMode
	// Limits overrides DefaultStageLimits for bounded streaming I/O.
	Limits StageLimits
	// ToolRootGuard optionally validates any HostRoot against dedicated trusted
	// toolroot directories before sandbox submission.
	ToolRootGuard *TrustedToolRootGuard
	// Now fixes deterministic UnixFS timestamps when non-zero.
	Now time.Time
	// Config carries provider-specific staged archive inputs (for example,
	// fetched/pinned package blobs or Forge input refs).
	Config any
}

// RequireSandboxOrFixture enforces fail-closed production staging: returns
// useSandbox=true when SandboxRunner and toolRoot are wired, fails closed with
// ErrSandboxFailed if Mode is StageModeSandbox and either is missing, and only
// returns useSandbox=false when StageModeFixtureOnly is explicitly requested.
func (s *StageContext) RequireSandboxOrFixture(toolRoot *forge_sandbox.SandboxRoot) (bool, error) {
	// Validate StageContext and StageMode before dispatching staging.
	if s == nil {
		return false, errors.Wrap(ErrInvalidPin, "stage context is nil")
	}
	if !s.Mode.Valid() {
		return false, errors.Wrapf(ErrSandboxFailed, "invalid stage mode %q", s.Mode)
	}
	if s.Mode == StageModeFixtureOnly {
		if s.SandboxRunner != nil && toolRoot != nil {
			return true, nil
		}
		return false, nil
	}

	// Production StageModeSandbox fails closed when SandboxRunner or ToolRoot is absent.
	if s.SandboxRunner == nil {
		return false, errors.Wrap(ErrSandboxFailed, "production staging requires Forge SandboxRunner (set StageModeFixtureOnly explicitly for hermetic tests)")
	}
	if toolRoot == nil || toolRoot.GetSource() == nil {
		return false, errors.Wrap(ErrHostRootForbidden, "production staging requires an explicit non-host ToolRoot (UnixfsRoot, OciRoot, or guarded HostRoot)")
	}
	if hr := toolRoot.GetHost(); hr != nil && s.ToolRootGuard != nil {
		if _, err := s.ToolRootGuard.ValidateToolRoot(hr.GetHostPath()); err != nil {
			return false, err
		}
	}
	return true, nil
}
