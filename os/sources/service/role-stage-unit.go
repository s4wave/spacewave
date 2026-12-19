package os_sources_service

import (
	"slices"
	"strings"

	os_sources "github.com/s4wave/spacewave/os/sources"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// roleStageUnit groups one provider kind, the exact OutputRoles it owns for a
// slot, and that slot's ProviderSourceSelection so same-provider base_root and
// kernel selections with distinct inputs or packages never overwrite each other.
type roleStageUnit struct {
	// provider is the os/sources provider staging these roles.
	provider os_sources.ProviderKind
	// roles lists the sorted OutputRoles staged by this unit.
	roles []os_sources.OutputRole
	// selection is the workspace ProviderSourceSelection governing these roles.
	selection *os_workspace.ProviderSourceSelection
	// key uniquely identifies (provider, slot selection) for batching identical slots.
	key string
}

// planRoleStageUnits partitions unsupplied required roles into deterministic
// provider+selection batches so independent base_root and kernel slots using
// the same provider keep their own selections.
func planRoleStageUnits(
	ws *os_workspace.SkiffOSWorkspace,
	profile *os_sources.TargetProfile,
	supplied map[os_sources.OutputRole]struct{},
) []roleStageUnit {
	// Resolve each remaining role to its owning provider and slot-specific selection.
	byKey := make(map[string]int)
	var units []roleStageUnit
	for _, role := range profile.RequiredOutputs {
		if _, ok := supplied[role]; ok {
			continue
		}
		provKind := profile.OutputOwners[role]
		sel := selectionForRoleSlot(ws, provKind, role)
		key := string(provKind) + "\x00" + selectionBatchKey(sel)
		if idx, exists := byKey[key]; exists {
			units[idx].roles = append(units[idx].roles, role)
			continue
		}
		byKey[key] = len(units)
		units = append(units, roleStageUnit{
			provider:  provKind,
			roles:     []os_sources.OutputRole{role},
			selection: sel,
			key:       key,
		})
	}

	// Sort each unit's roles and order units deterministically by key.
	for i := range units {
		slices.Sort(units[i].roles)
	}
	slices.SortFunc(units, func(a, b roleStageUnit) int {
		return strings.Compare(a.key, b.key)
	})
	return units
}

// selectionForRoleSlot returns the slot-specific ProviderSourceSelection for role.
func selectionForRoleSlot(
	ws *os_workspace.SkiffOSWorkspace,
	provKind os_sources.ProviderKind,
	role os_sources.OutputRole,
) *os_workspace.ProviderSourceSelection {
	// Match base_root to sys.BaseRoot, kernel/modules to sys.Kernel, and board roles to nil.
	sys := ws.GetSystemSources()
	wantKind := providerKindToWorkspace(provKind)
	switch role {
	case os_sources.OutputRoleBaseRoot:
		if sys.GetBaseRoot().GetProvider() == wantKind {
			return sys.GetBaseRoot()
		}
	case os_sources.OutputRoleKernel, os_sources.OutputRoleModules:
		if sys.GetKernel().GetProvider() == wantKind {
			return sys.GetKernel()
		}
	}
	return nil
}

// selectionBatchKey returns a canonical batch key for sel so identical or bare
// default selections coalesce while distinct selections stage independently.
func selectionBatchKey(sel *os_workspace.ProviderSourceSelection) string {
	// Treat nil or bare default board/SkiffOS/Buildroot selections with no custom inputs as default.
	if sel == nil || sel.SizeVT() == 0 {
		return ""
	}
	if !sel.GetProvider().IsExternalDistribution() && isBareSelection(sel) {
		return ""
	}
	tmp := &os_workspace.SystemSourcesConfig{BaseRoot: sel}
	return tmp.ActiveConfigDigest()
}

// isBareSelection reports whether sel sets no custom pins, packages, flags, or modes.
func isBareSelection(sel *os_workspace.ProviderSourceSelection) bool {
	return sel.GetSnapshotInput().SizeVT() == 0 &&
		sel.GetKeyringInput().SizeVT() == 0 &&
		len(sel.GetRequestedPackages()) == 0 &&
		len(sel.GetUseFlags()) == 0 &&
		strings.TrimSpace(sel.GetSuite()) == "" &&
		strings.TrimSpace(sel.GetComponent()) == "" &&
		strings.TrimSpace(sel.GetSnapshotRevision()) == "" &&
		strings.TrimSpace(sel.GetProfilePath()) == "" &&
		strings.TrimSpace(sel.GetChost()) == "" &&
		strings.TrimSpace(sel.GetPackagesIndexPath()) == "" &&
		strings.TrimSpace(sel.GetContainerImageDigest()) == "" &&
		strings.TrimSpace(sel.GetKernelPackagePrefix()) == "" &&
		sel.GetKernelConfigMode() == os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_UNKNOWN
}
