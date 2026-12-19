package os_sources_skiffos

import (
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_buildroot "github.com/s4wave/spacewave/os/sources/buildroot"
)

// Provider implements os_sources.Provider for SkiffOS workspaces: composing
// ordered board/config/override layers with full provenance tracing before
// delegating resolution and staging to Buildroot.
type Provider struct {
	// br is the underlying Buildroot provider invoked after layer composition.
	br *os_sources_buildroot.Provider
}

// NewProvider constructs a SkiffOS system source provider.
func NewProvider() *Provider {
	return &Provider{br: os_sources_buildroot.NewProvider()}
}

// Kind returns ProviderSkiffOS.
func (p *Provider) Kind() os_sources.ProviderKind {
	return os_sources.ProviderSkiffOS
}

// SupportedRoles returns all Spacewave OS output roles SkiffOS can supply.
func (p *Provider) SupportedRoles() []os_sources.OutputRole {
	return p.br.SupportedRoles()
}

// CanSupplyBoardAdapter returns true because SkiffOS owns board support,
// bootloader configs, firmware, device trees, and Spacewave initramfs inputs.
func (p *Provider) CanSupplyBoardAdapter() bool {
	return true
}

// Resolve composes ordered SkiffOS layers bottom-to-top with full override
// provenance, delegates Buildroot show-info and arch/ABI verification, and
// returns a SkiffOS-owned LockedPlan.
func (p *Provider) Resolve(ctx context.Context, req *os_sources.ResolveRequest) (*os_sources.LockedPlan, error) {
	// Validate request, SkiffOS snapshot pin, and compose ordered layers.
	if req == nil || req.Profile == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "skiffos resolve request requires target profile")
	}
	cfg, ok := req.Config.(*ResolveConfig)
	if !ok || cfg == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "skiffos Resolve requires *skiffos.ResolveConfig")
	}
	if strings.TrimSpace(cfg.SkiffOSSnapshot.Revision) == "" {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "skiffos repository revision pin is required")
	}
	composed, err := ComposeLayers(cfg.Layers)
	if err != nil {
		return nil, err
	}

	// Require a board layer whenever board adapter roles are owned by SkiffOS.
	for _, role := range req.OwnedOutputs {
		if role.IsBoardAdapterRole() && composed.BoardLayer == "" {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "skiffos role %s requires a board layer", role)
		}
	}

	// Populate underlying Buildroot config from composed SkiffOS fragments.
	brCfg := cfg.Buildroot
	brCfg.DefconfigRaw = composed.BuildrootConfig
	brCfg.DefconfigDigest = composed.BuildrootConfigDigest
	if len(composed.LinuxConfig) > 0 {
		brCfg.LinuxConfigRaw = composed.LinuxConfig
		brCfg.LinuxConfigDigest = composed.LinuxConfigDigest
	}
	if composed.BootProtocol != "" {
		brCfg.BootProtocol = composed.BootProtocol
	}

	// Delegate composed Buildroot solve and verify all Buildroot constraints.
	brReq := *req
	brReq.Config = &brCfg
	plan, err := p.br.Resolve(ctx, &brReq)
	if err != nil {
		return nil, err
	}

	// Collect ordered SkiffOS snapshot and layer pins ahead of Buildroot snapshots.
	layerSnaps := make([]os_sources.RepoSnapshotPin, 0, len(cfg.Layers)+1+len(plan.Pins.Snapshots))
	layerSnaps = append(layerSnaps, cfg.SkiffOSSnapshot)
	for _, l := range cfg.Layers {
		layerSnaps = append(layerSnaps, os_sources.RepoSnapshotPin{
			Name:     "skiffos-layer:" + l.Name,
			URI:      l.SourceURI,
			Revision: l.Revision,
		})
	}
	layerSnaps = append(layerSnaps, plan.Pins.Snapshots...)

	// Stamp SkiffOS identity, provenance, and final deterministic PlanDigest.
	plan.Provider = os_sources.ProviderSkiffOS
	plan.Pins.Provider = os_sources.ProviderSkiffOS
	plan.Pins.Snapshots = layerSnaps
	plan.Trust.Provider = os_sources.ProviderSkiffOS
	plan.Provenance = composed.Provenance
	plan.PlanDigest = plan.ComputeDigest()
	return plan, nil
}

// StagePlan delegates Buildroot staging and attributes the resulting verified
// UnixFS StagedOutputs to ProviderSkiffOS.
func (p *Provider) StagePlan(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
) ([]*os_sources.StagedOutput, error) {
	// Validate SkiffOS LockedPlan and extract wrapped Buildroot StageConfig.
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	if sctx == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "skiffos stage context is nil")
	}
	cfg, ok := sctx.Config.(*StageConfig)
	if !ok || cfg == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "skiffos StagePlan requires *skiffos.StageConfig")
	}

	// Delegate staging to Buildroot using a cloned plan stamped for Buildroot.
	brPlan := *plan
	brPlan.Provider = os_sources.ProviderBuildroot
	brPlan.PlanDigest = brPlan.ComputeDigest()
	brCtx := *sctx
	brCtx.Config = &cfg.Buildroot
	outs, err := p.br.StagePlan(ctx, &brPlan, &brCtx)
	if err != nil {
		return nil, err
	}

	// Re-attribute all staged outputs and file ownership back to SkiffOS.
	for _, o := range outs {
		o.Provider = os_sources.ProviderSkiffOS
		o.PlanDigest = plan.PlanDigest
		o.Trust.Provider = os_sources.ProviderSkiffOS
		o.CanSupplyBoardAdapter = true
		o.FileOwners = slices.Clone(o.FileOwners)
		for i := range o.FileOwners {
			o.FileOwners[i].Provider = os_sources.ProviderSkiffOS
		}
	}
	return outs, nil
}

var _ os_sources.Provider = (*Provider)(nil)
