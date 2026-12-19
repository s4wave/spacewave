package os_sources_service

import (
	"context"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_all "github.com/s4wave/spacewave/os/sources/all"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// AssembleForBuildRunRequest carries the verified workspace, disposable child
// Space, Forge placement, dedicated ToolRoot, and optional pre-staged board
// outputs so os/build/service and OSSourcesService share one assembly path.
type AssembleForBuildRunRequest struct {
	// ParentSpaceID is the parent Space SharedObject ID requesting staging.
	ParentSpaceID string
	// ParentWS reads pinned Space World provider inputs (read-only).
	ParentWS world.WorldState
	// Workspace is the validated saved SkiffOSWorkspace.
	Workspace *os_workspace.SkiffOSWorkspace
	// ChildEngine commits staged UnixFS output trees inside the disposable child Space.
	ChildEngine world.Engine
	// ChildWS watches Forge Jobs and reads staged UnixFS trees inside the child Space.
	ChildWS world.WorldState
	// ChildClusterKey names the Forge Cluster inside the disposable child Space.
	ChildClusterKey string
	// Sender is the authenticated writer peer ID submitting staging Forge Jobs.
	Sender peer.ID
	// Placement optionally pins staging Jobs to the approved Worker/Device peer.
	Placement *forge_worker.Placement
	// ToolRoot is the non-host Forge Sandbox toolroot required in StageModeSandbox.
	ToolRoot *forge_sandbox.SandboxRoot
	// ToolRootGuard enforces symlink-aware dedicated trusted toolroot confinement.
	ToolRootGuard *os_sources.TrustedToolRootGuard
	// SandboxRunner optionally overrides ForgeSandboxExecutor in tests.
	SandboxRunner os_sources.SandboxExecutor
	// StageMode defaults to StageModeSandbox (fail-closed); StageModeFixtureOnly is test-only.
	StageMode os_sources.StageMode
	// BoardRoleOutputs supplies already-staged verified board adapter StagedOutputs
	// (for example, produced by os/build's SkiffOS Forge Job).
	BoardRoleOutputs []*os_sources.StagedOutput
	// BoardRoleArchives optionally supplies pinned tar archives for board roles staged here.
	BoardRoleArchives map[os_sources.OutputRole][]byte
	// Registry supplies the five os/sources providers (defaults to NewDefaultRegistry).
	Registry *os_sources.Registry
	// Verifier verifies Ed25519 and isolated OpenPGP signatures (defaults to CompositeTrustVerifier).
	Verifier os_sources.TrustVerifier
	// Now overrides the UTC verification and UnixFS timestamp when non-zero.
	Now time.Time
}

// AssembleForBuildRun resolves and stages every active provider for
// req.Workspace inside the disposable child Space, merges any pre-staged board
// adapter outputs, and returns a single verified os_sources.HandoffManifest.
func AssembleForBuildRun(
	ctx context.Context,
	req AssembleForBuildRunRequest,
) (*os_sources.HandoffManifest, error) {
	// Validate workspace, target profile, and fail-closed production sandbox prerequisites.
	if req.ParentWS == nil || req.ChildEngine == nil || req.ChildWS == nil || req.Workspace == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "parent world, child space, and workspace are required")
	}
	profile, err := DeriveTargetProfile(req.Workspace)
	if err != nil {
		return nil, err
	}
	if _, err := ValidateWorkspaceProviderPins(ctx, req.ParentWS, req.Workspace); err != nil {
		return nil, err
	}
	mode := req.StageMode
	if mode == "" {
		mode = os_sources.StageModeSandbox
	}
	if mode == os_sources.StageModeSandbox && req.ToolRoot == nil {
		return nil, errors.Wrap(ErrToolRootRequired, "production staging requires an explicit non-host ToolRoot")
	}

	// Build the Forge Sandbox executor bound strictly to the disposable child Space.
	runner := req.SandboxRunner
	if runner == nil && mode == os_sources.StageModeSandbox {
		clusterKey := strings.TrimSpace(req.ChildClusterKey)
		if clusterKey == "" {
			clusterKey = defaultClusterKey
		}
		exec, eerr := os_sources.NewForgeSandboxExecutor(
			req.ChildEngine,
			req.ChildWS,
			clusterKey,
			req.Sender,
			req.Placement,
			req.ToolRootGuard,
		)
		if eerr != nil {
			return nil, eerr
		}
		runner = exec
	}
	reg := req.Registry
	if reg == nil {
		var rerr error
		reg, rerr = os_sources_all.NewDefaultRegistry()
		if rerr != nil {
			return nil, rerr
		}
	}
	verifier := req.Verifier
	if verifier == nil {
		verifier = os_sources.NewCompositeTrustVerifier()
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// Collect any pre-staged board outputs and determine remaining roles to stage per provider.
	allOutputs := make([]*os_sources.StagedOutput, 0, len(profile.RequiredOutputs))
	suppliedRoles := make(map[os_sources.OutputRole]struct{}, len(req.BoardRoleOutputs))
	for _, out := range req.BoardRoleOutputs {
		if out == nil {
			continue
		}
		allOutputs = append(allOutputs, out)
		suppliedRoles[out.Role] = struct{}{}
	}
	stageUnits := planRoleStageUnits(req.Workspace, profile, suppliedRoles)

	// Resolve and stage each provider+selection unit in deterministic order.
	for _, unit := range stageUnits {
		prov, perr := reg.Get(unit.provider)
		if perr != nil {
			return nil, perr
		}
		cfgs, cerr := loadProviderConfigs(
			ctx,
			req.ParentWS,
			req.Workspace,
			profile,
			unit.provider,
			unit.selection,
			unit.roles,
			req.BoardRoleArchives,
			req.ToolRoot,
		)
		if cerr != nil {
			return nil, cerr
		}
		plan, rerr := prov.Resolve(ctx, &os_sources.ResolveRequest{
			EntryLevel:   profile.EntryLevel,
			Profile:      profile,
			OwnedOutputs: unit.roles,
			Verifier:     verifier,
			Now:          now,
			Config:       cfgs.resolveConfig,
		})
		if rerr != nil {
			return nil, rerr
		}
		staged, serr := prov.StagePlan(ctx, plan, &os_sources.StageContext{
			Engine:        req.ChildEngine,
			WorldState:    req.ChildWS,
			SpaceID:       req.ParentSpaceID,
			Profile:       profile,
			Verifier:      verifier,
			SandboxRunner: runner,
			Mode:          mode,
			ToolRootGuard: req.ToolRootGuard,
			Now:           now,
			Config:        cfgs.stageConfig,
		})
		if serr != nil {
			return nil, serr
		}
		allOutputs = append(allOutputs, staged...)
	}

	// Verify all target compatibility, s4fs, firmware, collision, and immutable-root gates.
	return os_sources.AssembleHandoff(profile, allOutputs)
}
