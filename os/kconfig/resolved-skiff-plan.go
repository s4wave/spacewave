package os_kconfig

import (
	"slices"
	"strings"
)

// ResolvedSkiffPlan holds the deterministic SkiffOS layer expansion, merge
// order, diagnostics, and plan digest.
type ResolvedSkiffPlan struct {
	// RequestedLayers lists the user-requested layer names in user order.
	RequestedLayers []string
	// WorkspaceName records the SKIFF_WORKSPACE override namespace resolved.
	WorkspaceName string
	// EffectiveLayers lists every participating layer in SkiffOS merge order.
	EffectiveLayers []*ResolvedSkiffLayer
	// Diagnostics lists cycle, missing-layer, and override-overlap findings.
	Diagnostics []*Diagnostic
	// Blocked reports whether any error diagnostic blocks Kconfig solving.
	Blocked bool
	// PlanDigest is the deterministic SHA-256 hex digest of pinned inputs and order.
	PlanDigest string
}

// BuildFragmentLayers converts the resolved plan into ordered FragmentLayer
// inputs for domain, omitting layers that contribute no fragments for domain.
func (p *ResolvedSkiffPlan) BuildFragmentLayers(domain KconfigDomain) []*FragmentLayer {
	// Return nil when no plan is available.
	if p == nil {
		return nil
	}

	// Collect domain fragment files in exact effective merge order.
	var layers []*FragmentLayer
	for _, layer := range p.EffectiveLayers {
		files := layerDomainFiles(layer, domain)
		if len(files) == 0 {
			continue
		}
		layers = append(layers, &FragmentLayer{
			Name:   layer.Name,
			Origin: layer.Origin,
			Dir:    layer.Dir,
			Files:  slices.Clone(files),
		})
	}
	return layers
}

// BuildrootExternalDirs returns the read-only BR2_EXTERNAL directory paths in
// effective merge order, deduplicated while preserving order.
func (p *ResolvedSkiffPlan) BuildrootExternalDirs() []string {
	// Return nil when no plan is available.
	if p == nil {
		return nil
	}

	// Collect unique buildroot_ext paths in effective layer order.
	seen := make(map[string]bool)
	var dirs []string
	for _, layer := range p.EffectiveLayers {
		if !layer.HasBuildrootExt || layer.BuildrootExtDir == "" {
			continue
		}
		if seen[layer.BuildrootExtDir] {
			continue
		}
		seen[layer.BuildrootExtDir] = true
		dirs = append(dirs, layer.BuildrootExtDir)
	}
	return dirs
}

// BuildrootPatchesDirs returns the read-only buildroot_patches directory paths
// in effective merge order, deduplicated while preserving order.
func (p *ResolvedSkiffPlan) BuildrootPatchesDirs() []string {
	return p.collectLayerDirs(func(l *ResolvedSkiffLayer) string { return l.BuildrootPatchesDir })
}

// KernelPatchesDirs returns the read-only kernel_patches directory paths in
// effective merge order, deduplicated while preserving order.
func (p *ResolvedSkiffPlan) KernelPatchesDirs() []string {
	return p.collectLayerDirs(func(l *ResolvedSkiffLayer) string { return l.KernelPatchesDir })
}

// UbootPatchesDirs returns the read-only uboot_patches directory paths in
// effective merge order, deduplicated while preserving order.
func (p *ResolvedSkiffPlan) UbootPatchesDirs() []string {
	return p.collectLayerDirs(func(l *ResolvedSkiffLayer) string { return l.UbootPatchesDir })
}

// RootOverlayDirs returns the read-only root_overlay directory paths in
// effective merge order, deduplicated while preserving order.
func (p *ResolvedSkiffPlan) RootOverlayDirs() []string {
	return p.collectLayerDirs(func(l *ResolvedSkiffLayer) string { return l.RootOverlayDir })
}

// TargetOptimizationFlags concatenates all layer cflags/ snippets in effective
// merge order, matching SkiffOS scripts/build_configs.sh BR2_TARGET_OPTIMIZATION.
func (p *ResolvedSkiffPlan) TargetOptimizationFlags() string {
	if p == nil {
		return ""
	}
	var parts []string
	for _, layer := range p.EffectiveLayers {
		parts = append(parts, layer.Cflags...)
	}
	return strings.Join(parts, " ")
}

// collectLayerDirs collects unique non-empty directory paths extracted by getter.
func (p *ResolvedSkiffPlan) collectLayerDirs(getter func(*ResolvedSkiffLayer) string) []string {
	// Walk effective layers in merge order and deduplicate non-empty directory paths.
	if p == nil {
		return nil
	}
	seen := make(map[string]bool)
	var dirs []string
	for _, layer := range p.EffectiveLayers {
		dir := strings.TrimSpace(getter(layer))
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	return dirs
}
