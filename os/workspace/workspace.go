// Package os_workspace defines the SkiffOSWorkspace World object contract,
// optimistic save operations, and conflict detection shared by the OS Editor
// UI, TUI, and Spacewave OS build Flowgraph.
package os_workspace

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// Validate checks that SkiffOSWorkspace has a name, board, and valid layers.
func (w *SkiffOSWorkspace) Validate() error {
	// Require a workspace name and target board.
	if w == nil {
		return errors.New("workspace: config cannot be nil")
	}
	if strings.TrimSpace(w.GetName()) == "" {
		return errors.New("workspace: name is required")
	}
	if strings.TrimSpace(w.GetBoard()) == "" {
		return errors.New("workspace: board is required")
	}

	// Ensure every configured layer carries a non-empty name without overlapping dependency overrides.
	for _, layer := range w.GetLayers() {
		if strings.TrimSpace(layer.GetName()) == "" {
			return errors.New("workspace: layer name cannot be empty")
		}
		added := make(map[string]struct{}, len(layer.GetAddedDependencies()))
		for _, dep := range layer.GetAddedDependencies() {
			added[strings.TrimSpace(dep)] = struct{}{}
		}
		for _, dep := range layer.GetRemovedDependencies() {
			if _, ok := added[strings.TrimSpace(dep)]; ok {
				return errors.Errorf("workspace: layer %q lists dependency %q in both added and removed sets", layer.GetName(), dep)
			}
		}
	}

	// Validate additive Spacewave OS system source provider settings when present.
	if err := w.GetSystemSources().Validate(); err != nil {
		return err
	}
	return nil
}

// CanonicalDigest returns a deterministic SHA-256 hex digest of the workspace's
// authoritative fields, excluding transient draft_revision and base_revision_digest.
func (w *SkiffOSWorkspace) CanonicalDigest() string {
	// Build a normalized copy with deterministic map ordering through canonical text.
	if w == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("name=" + strings.TrimSpace(w.GetName()) + "\n")
	b.WriteString("board=" + strings.TrimSpace(w.GetBoard()) + "\n")
	b.WriteString("workspace=" + strings.TrimSpace(w.GetSkiffWorkspaceName()) + "\n")
	b.WriteString("mode=" + w.GetSourceMode().String() + "\n")

	// Include pinned source revisions and verified configuration digests.
	b.WriteString("skiffos_key=" + strings.TrimSpace(w.GetSkiffosSourceKey()) + "\n")
	b.WriteString("skiffos_rev=" + strings.TrimSpace(w.GetSkiffosRevision()) + "\n")
	b.WriteString("buildroot_key=" + strings.TrimSpace(w.GetBuildrootSourceKey()) + "\n")
	b.WriteString("buildroot_rev=" + strings.TrimSpace(w.GetBuildrootRevision()) + "\n")
	b.WriteString("linux_rev=" + strings.TrimSpace(w.GetLinuxRevision()) + "\n")

	// Include verified configuration, release, and offline download archive pins.
	b.WriteString("br_digest=" + strings.TrimSpace(w.GetBuildrootConfigDigest()) + "\n")
	b.WriteString("linux_digest=" + strings.TrimSpace(w.GetLinuxConfigDigest()) + "\n")
	b.WriteString("release=" + strings.TrimSpace(w.GetReleaseObjectKey()) + "\n")
	if dlKey, dlRev := strings.TrimSpace(w.GetDownloadsSourceKey()), strings.TrimSpace(w.GetDownloadsRevision()); dlKey != "" || dlRev != "" {
		b.WriteString("downloads_key=" + dlKey + "\n")
		b.WriteString("downloads_rev=" + dlRev + "\n")
	}

	// Include ordered layers and their pinned sources and dependency overrides.
	for _, layer := range w.GetLayers() {
		b.WriteString("layer=" + layer.GetName() + "|" + layer.GetSourceObjectKey() + "|" + layer.GetSubpath() + "|" + layer.GetSourceRevision() + "\n")
		for _, dep := range slices.Sorted(slices.Values(layer.GetAddedDependencies())) {
			b.WriteString("  +dep=" + dep + "\n")
		}
		for _, dep := range slices.Sorted(slices.Values(layer.GetRemovedDependencies())) {
			b.WriteString("  -dep=" + dep + "\n")
		}
	}

	// Include sorted package trees and override fragments.
	for _, tree := range w.GetPackageTrees() {
		b.WriteString("pkg_tree=" + tree + "\n")
	}
	frags := sortedOverrideFragments(w.GetOverrideFragments())
	for _, frag := range frags {
		b.WriteString("frag=" + frag.GetPath() + "\n" + frag.GetContent() + "\n---\n")
	}
	writeSystemSourcesDigest(&b, w.GetSystemSources())
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// GetOverrideFragment returns the saved override fragment content for path, or empty.
func (w *SkiffOSWorkspace) GetOverrideFragment(path string) string {
	target := strings.TrimSpace(path)
	for _, frag := range w.GetOverrideFragments() {
		if strings.TrimSpace(frag.GetPath()) == target {
			return frag.GetContent()
		}
	}
	return ""
}

// SetOverrideFragment inserts, updates, or deletes the override fragment for
// path while maintaining deterministic path-sorted order.
func (w *SkiffOSWorkspace) SetOverrideFragment(path, content string) {
	// Remove empty fragments or replace any existing entry for path.
	target := strings.TrimSpace(path)
	if w == nil || target == "" {
		return
	}
	next := make([]*WorkspaceOverrideFragment, 0, len(w.OverrideFragments)+1)
	for _, frag := range w.OverrideFragments {
		if strings.TrimSpace(frag.GetPath()) == target {
			continue
		}
		if strings.TrimSpace(frag.GetPath()) != "" && strings.TrimSpace(frag.GetContent()) != "" {
			next = append(next, &WorkspaceOverrideFragment{
				Path:    strings.TrimSpace(frag.GetPath()),
				Content: frag.GetContent(),
			})
		}
	}
	if strings.TrimSpace(content) != "" {
		next = append(next, &WorkspaceOverrideFragment{
			Path:    target,
			Content: content,
		})
	}
	w.OverrideFragments = sortedOverrideFragments(next)
}

// sortedOverrideFragments returns a cloned path-sorted slice of fragments.
func sortedOverrideFragments(frags []*WorkspaceOverrideFragment) []*WorkspaceOverrideFragment {
	out := make([]*WorkspaceOverrideFragment, 0, len(frags))
	for _, frag := range frags {
		if frag == nil || strings.TrimSpace(frag.GetPath()) == "" {
			continue
		}
		out = append(out, &WorkspaceOverrideFragment{
			Path:    strings.TrimSpace(frag.GetPath()),
			Content: frag.GetContent(),
		})
	}
	slices.SortFunc(out, func(a, b *WorkspaceOverrideFragment) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	return out
}

// DetectConflicts performs a three-way comparison between base, local draft,
// and remote committed head workspaces, returning deterministic ConflictEntry
// records for workspace fields and Kconfig fragment symbols that diverged.
func DetectConflicts(base, local, remote *SkiffOSWorkspace) []*ConflictEntry {
	// Compare top-level scalar workspace fields.
	var conflicts []*ConflictEntry
	addFieldConflict := func(target, bVal, lVal, rVal string) {
		if lVal != bVal && rVal != bVal && lVal != rVal {
			conflicts = append(conflicts, &ConflictEntry{
				Kind:        ConflictKind_CONFLICT_KIND_WORKSPACE_FIELD,
				Target:      target,
				BaseValue:   bVal,
				LocalValue:  lVal,
				RemoteValue: rVal,
			})
		}
	}
	addFieldConflict("name", base.GetName(), local.GetName(), remote.GetName())
	addFieldConflict("board", base.GetBoard(), local.GetBoard(), remote.GetBoard())
	addFieldConflict("skiffos_revision", base.GetSkiffosRevision(), local.GetSkiffosRevision(), remote.GetSkiffosRevision())
	addFieldConflict("buildroot_revision", base.GetBuildrootRevision(), local.GetBuildrootRevision(), remote.GetBuildrootRevision())
	addFieldConflict("linux_revision", base.GetLinuxRevision(), local.GetLinuxRevision(), remote.GetLinuxRevision())

	// Compare offline downloads pins and ordered layer selections.
	addFieldConflict("downloads_source_key", base.GetDownloadsSourceKey(), local.GetDownloadsSourceKey(), remote.GetDownloadsSourceKey())
	addFieldConflict("downloads_revision", base.GetDownloadsRevision(), local.GetDownloadsRevision(), remote.GetDownloadsRevision())
	addFieldConflict("layers", formatLayerNames(base), formatLayerNames(local), formatLayerNames(remote))

	// Compare Spacewave OS system source mode, board adapter, and provider selections.
	addFieldConflict(
		"source_mode",
		base.GetSourceMode().String(),
		local.GetSourceMode().String(),
		remote.GetSourceMode().String(),
	)
	addFieldConflict(
		"board_adapter_provider",
		base.EffectiveBoardAdapterProvider().String(),
		local.EffectiveBoardAdapterProvider().String(),
		remote.EffectiveBoardAdapterProvider().String(),
	)
	addFieldConflict(
		"base_root_provider",
		formatProviderSummary(base.GetSystemSources().GetBaseRoot()),
		formatProviderSummary(local.GetSystemSources().GetBaseRoot()),
		formatProviderSummary(remote.GetSystemSources().GetBaseRoot()),
	)
	addFieldConflict(
		"kernel_provider",
		formatProviderSummary(base.GetSystemSources().GetKernel()),
		formatProviderSummary(local.GetSystemSources().GetKernel()),
		formatProviderSummary(remote.GetSystemSources().GetKernel()),
	)

	// Compare per-symbol assignments inside Buildroot and Linux override fragments.
	for _, domain := range []os_kconfig.KconfigDomain{
		os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	} {
		baseSyms := extractOverrideSymbols(base.GetOverrideFragments(), domain)
		localSyms := extractOverrideSymbols(local.GetOverrideFragments(), domain)
		remoteSyms := extractOverrideSymbols(remote.GetOverrideFragments(), domain)
		allNames := make(map[string]struct{}, len(baseSyms)+len(localSyms)+len(remoteSyms))
		for k := range baseSyms {
			allNames[k] = struct{}{}
		}
		for k := range localSyms {
			allNames[k] = struct{}{}
		}
		for k := range remoteSyms {
			allNames[k] = struct{}{}
		}
		for _, sym := range slices.Sorted(maps.Keys(allNames)) {
			bVal := baseSyms[sym]
			lVal := localSyms[sym]
			rVal := remoteSyms[sym]
			if lVal != bVal && rVal != bVal && lVal != rVal {
				conflicts = append(conflicts, &ConflictEntry{
					Kind:        ConflictKind_CONFLICT_KIND_KCONFIG_SYMBOL,
					Domain:      domain,
					Target:      sym,
					BaseValue:   bVal,
					LocalValue:  lVal,
					RemoteValue: rVal,
				})
			}
		}
	}

	// Sort conflicts deterministically by kind, domain, and target name.
	slices.SortFunc(conflicts, func(a, b *ConflictEntry) int {
		if c := cmp.Compare(a.GetKind(), b.GetKind()); c != 0 {
			return c
		}
		if c := cmp.Compare(a.GetDomain(), b.GetDomain()); c != 0 {
			return c
		}
		return cmp.Compare(a.GetTarget(), b.GetTarget())
	})
	return conflicts
}

// formatLayerNames returns a canonical comma-joined list of layer names.
func formatLayerNames(ws *SkiffOSWorkspace) string {
	names := make([]string, 0, len(ws.GetLayers()))
	for _, layer := range ws.GetLayers() {
		names = append(names, layer.GetName())
	}
	return strings.Join(names, ",")
}

// extractOverrideSymbols extracts Kconfig symbol assignments matching domain
// from all workspace override fragments.
func extractOverrideSymbols(fragments []*WorkspaceOverrideFragment, domain os_kconfig.KconfigDomain) map[string]string {
	prefix := os_kconfig.DomainPrefix(domain)
	out := make(map[string]string)
	for _, frag := range sortedOverrideFragments(fragments) {
		content := frag.GetContent()
		for line := range strings.Lines(content) {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if strings.HasPrefix(trimmed, "# ") && strings.HasSuffix(trimmed, " is not set") {
				sym := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, "# "), " is not set"))
				if prefix == "" || strings.HasPrefix(sym, prefix) {
					out[sym] = "n"
				}
				continue
			}
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			name, val, ok := strings.Cut(trimmed, "=")
			if !ok {
				continue
			}
			name = strings.TrimSpace(name)
			if prefix == "" || strings.HasPrefix(name, prefix) {
				out[name] = strings.TrimSpace(val)
			}
		}
	}
	return out
}

// _ is a type assertion.
var _ block.Block = (*SkiffOSWorkspace)(nil)
