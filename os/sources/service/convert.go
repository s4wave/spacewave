package os_sources_service

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// providerKindFromWorkspace converts a workspace proto provider enum into an
// os/sources.ProviderKind.
func providerKindFromWorkspace(k os_workspace.SystemSourceProviderKind) (os_sources.ProviderKind, error) {
	switch k {
	case os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN,
		os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS:
		return os_sources.ProviderSkiffOS, nil
	case os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_BUILDROOT:
		return os_sources.ProviderBuildroot, nil
	case os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN:
		return os_sources.ProviderDebian, nil
	case os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_GENTOO:
		return os_sources.ProviderGentoo, nil
	case os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH:
		return os_sources.ProviderArch, nil
	default:
		return "", errors.Wrapf(os_sources.ErrInvalidPin, "unsupported provider kind %d", k)
	}
}

// providerKindToWorkspace converts an os/sources.ProviderKind into the
// workspace proto enum.
func providerKindToWorkspace(k os_sources.ProviderKind) os_workspace.SystemSourceProviderKind {
	switch k {
	case os_sources.ProviderBuildroot:
		return os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_BUILDROOT
	case os_sources.ProviderSkiffOS:
		return os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS
	case os_sources.ProviderDebian:
		return os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN
	case os_sources.ProviderGentoo:
		return os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_GENTOO
	case os_sources.ProviderArch:
		return os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH
	default:
		return os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN
	}
}

// entryLevelFromWorkspace converts SystemSourceMode to os/sources.EntryLevel.
func entryLevelFromWorkspace(m os_workspace.SystemSourceMode) os_sources.EntryLevel {
	switch m {
	case os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_STANDALONE_BUILDROOT:
		return os_sources.EntryLevelBuildroot
	case os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS:
		return os_sources.EntryLevelSpacewaveOS
	default:
		return os_sources.EntryLevelSkiffOS
	}
}

// outputRoleToProto converts an os/sources.OutputRole into the wire OutputRole enum.
func outputRoleToProto(r os_sources.OutputRole) OutputRole {
	switch r {
	case os_sources.OutputRoleBaseRoot:
		return OutputRole_OUTPUT_ROLE_BASE_ROOT
	case os_sources.OutputRoleKernel:
		return OutputRole_OUTPUT_ROLE_KERNEL
	case os_sources.OutputRoleModules:
		return OutputRole_OUTPUT_ROLE_MODULES
	case os_sources.OutputRoleFirmware:
		return OutputRole_OUTPUT_ROLE_FIRMWARE
	case os_sources.OutputRoleDeviceTrees:
		return OutputRole_OUTPUT_ROLE_DEVICE_TREES
	case os_sources.OutputRoleBootloader:
		return OutputRole_OUTPUT_ROLE_BOOTLOADER
	case os_sources.OutputRoleInitramfsInputs:
		return OutputRole_OUTPUT_ROLE_INITRAMFS_INPUTS
	default:
		return OutputRole_OUTPUT_ROLE_UNKNOWN
	}
}

// outputRoleFromProto converts a wire OutputRole enum into os/sources.OutputRole.
func outputRoleFromProto(r OutputRole) (os_sources.OutputRole, error) {
	switch r {
	case OutputRole_OUTPUT_ROLE_BASE_ROOT:
		return os_sources.OutputRoleBaseRoot, nil
	case OutputRole_OUTPUT_ROLE_KERNEL:
		return os_sources.OutputRoleKernel, nil
	case OutputRole_OUTPUT_ROLE_MODULES:
		return os_sources.OutputRoleModules, nil
	case OutputRole_OUTPUT_ROLE_FIRMWARE:
		return os_sources.OutputRoleFirmware, nil
	case OutputRole_OUTPUT_ROLE_DEVICE_TREES:
		return os_sources.OutputRoleDeviceTrees, nil
	case OutputRole_OUTPUT_ROLE_BOOTLOADER:
		return os_sources.OutputRoleBootloader, nil
	case OutputRole_OUTPUT_ROLE_INITRAMFS_INPUTS:
		return os_sources.OutputRoleInitramfsInputs, nil
	default:
		return "", errors.Wrapf(os_sources.ErrInvalidPin, "unsupported output role %d", r)
	}
}

// kernelConfigModeToProto converts os/sources.KernelConfigMode to the workspace proto enum.
func kernelConfigModeToProto(m os_sources.KernelConfigMode) os_workspace.KernelConfigMode {
	switch m {
	case os_sources.KernelConfigModeSourceKconfig:
		return os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_SOURCE_KCONFIG
	case os_sources.KernelConfigModePrebuiltPublished:
		return os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_PUBLISHED_CONFIG
	case os_sources.KernelConfigModePrebuiltOpaque:
		return os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_OPAQUE
	default:
		return os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_UNKNOWN
	}
}

// kernelConfigModeFromProto converts a workspace KernelConfigMode enum into os/sources.KernelConfigMode.
func kernelConfigModeFromProto(
	m os_workspace.KernelConfigMode,
	prov os_sources.ProviderKind,
) os_sources.KernelConfigMode {
	switch m {
	case os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_SOURCE_KCONFIG:
		return os_sources.KernelConfigModeSourceKconfig
	case os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_PUBLISHED_CONFIG:
		return os_sources.KernelConfigModePrebuiltPublished
	case os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_OPAQUE:
		return os_sources.KernelConfigModePrebuiltOpaque
	default:
		if prov == os_sources.ProviderSkiffOS || prov == os_sources.ProviderBuildroot {
			return os_sources.KernelConfigModeSourceKconfig
		}
		return os_sources.KernelConfigModePrebuiltPublished
	}
}

// slotNameFromProto maps SourceSlot to its canonical workspace PreservedProviderDraft slot string.
func slotNameFromProto(slot SourceSlot) (string, error) {
	switch slot {
	case SourceSlot_SOURCE_SLOT_BASE_ROOT:
		return os_workspace.SourceSlotBaseRootName, nil
	case SourceSlot_SOURCE_SLOT_KERNEL:
		return os_workspace.SourceSlotKernelName, nil
	default:
		return "", errors.Wrap(os_sources.ErrInvalidPin, "slot must be SOURCE_SLOT_BASE_ROOT or SOURCE_SLOT_KERNEL")
	}
}

// DeriveTargetProfile builds a validated os/sources.TargetProfile from a saved
// SkiffOSWorkspace while preserving pinned board adapter ownership and
// independent base_root and kernel provider assignments.
func DeriveTargetProfile(ws *os_workspace.SkiffOSWorkspace) (*os_sources.TargetProfile, error) {
	// Resolve board adapter, base_root, and kernel providers while blocking root-only board claims.
	if err := ws.Validate(); err != nil {
		return nil, err
	}
	boardProv, err := providerKindFromWorkspace(ws.EffectiveBoardAdapterProvider())
	if err != nil {
		return nil, err
	}
	if !ws.EffectiveBoardAdapterProvider().CanSupplyBoardAdapter() {
		return nil, errors.Wrapf(os_sources.ErrRootOnlyBoardReplace, "provider %s", boardProv)
	}
	rootProv, err := providerKindFromWorkspace(ws.EffectiveBaseRootProvider())
	if err != nil {
		return nil, err
	}
	kernelProv, err := providerKindFromWorkspace(ws.EffectiveKernelProvider())
	if err != nil {
		return nil, err
	}

	// Derive canonical arch, ABI, boot protocol, s4fs requirement, and board drivers.
	sys := ws.GetSystemSources()
	arch := os_sources.ArchAMD64
	if rawArch := strings.TrimSpace(sys.GetTargetArch()); rawArch != "" {
		norm, ok := os_sources.NormalizeArch(rawArch)
		if !ok {
			return nil, errors.Wrapf(os_sources.ErrArchMismatch, "unsupported target arch %q", rawArch)
		}
		arch = norm
	}
	abi := os_sources.ABIGlibc
	if rawABI := strings.ToLower(strings.TrimSpace(sys.GetTargetAbi())); rawABI != "" {
		abi = os_sources.UserspaceABI(rawABI)
	}
	bootProto := os_sources.BootProtocolBIOSBzImage
	if rawBoot := strings.ToLower(strings.TrimSpace(sys.GetBootProtocol())); rawBoot != "" {
		bootProto = os_sources.BootProtocol(rawBoot)
	}

	// Build required outputs and deterministic single-owner assignments.
	requireS4FS := sys.GetRequireS4Fs()
	if sys.SizeVT() == 0 && ws.GetSourceMode() == os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS {
		requireS4FS = true
	}
	drivers := slices.Clone(sys.GetRequiredDrivers())
	if len(drivers) == 0 && ws.GetSourceMode() == os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS {
		drivers = []string{"virtio_blk", "ext4"}
	}
	firmware := slices.Clone(sys.GetRequiredFirmware())
	reqOutputs := []os_sources.OutputRole{
		os_sources.OutputRoleBaseRoot,
		os_sources.OutputRoleKernel,
		os_sources.OutputRoleModules,
		os_sources.OutputRoleBootloader,
		os_sources.OutputRoleInitramfsInputs,
	}
	owners := map[os_sources.OutputRole]os_sources.ProviderKind{
		os_sources.OutputRoleBaseRoot:        rootProv,
		os_sources.OutputRoleKernel:          kernelProv,
		os_sources.OutputRoleModules:         kernelProv,
		os_sources.OutputRoleBootloader:      boardProv,
		os_sources.OutputRoleInitramfsInputs: boardProv,
	}
	if len(firmware) > 0 {
		reqOutputs = append(reqOutputs, os_sources.OutputRoleFirmware)
		owners[os_sources.OutputRoleFirmware] = boardProv
	}

	// Validate the assembled TargetProfile before returning.
	profile := &os_sources.TargetProfile{
		Name:             strings.TrimSpace(ws.GetName()),
		Board:            strings.TrimSpace(ws.GetBoard()),
		EntryLevel:       entryLevelFromWorkspace(ws.GetSourceMode()),
		Arch:             arch,
		UserspaceABI:     abi,
		BootProtocol:     bootProto,
		RequireS4FS:      requireS4FS,
		RequiredDrivers:  drivers,
		RequiredFirmware: firmware,
		RequiredOutputs:  reqOutputs,
		OutputOwners:     owners,
		BoardAdapter:     boardProv,
		RootPolicy:       os_sources.DefaultImmutableRootPolicy(),
	}
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	return profile, nil
}

// roleOwnersToProto returns sorted RoleOwnerEntry slices for deterministic responses.
func roleOwnersToProto(owners map[os_sources.OutputRole]os_sources.ProviderKind) []*RoleOwnerEntry {
	roles := slices.Sorted(maps.Keys(owners))
	out := make([]*RoleOwnerEntry, 0, len(roles))
	for _, r := range roles {
		out = append(out, &RoleOwnerEntry{
			Role:     outputRoleToProto(r),
			Provider: providerKindToWorkspace(owners[r]),
		})
	}
	return out
}

// kconfigVisibility computes show_linux_kconfig and offer_switch_to_source_kernel
// from a kernel config mode.
func kconfigVisibility(mode os_workspace.KernelConfigMode) (showKconfig bool, offerSwitch bool) {
	switch mode {
	case os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_PUBLISHED_CONFIG,
		os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_OPAQUE:
		return false, true
	default:
		return true, false
	}
}

// lockedPlanToProto converts an os/sources.LockedPlan into LockedPlanSummary.
func lockedPlanToProto(plan *os_sources.LockedPlan) *LockedPlanSummary {
	// Guard nil plans and copy top-level target and trust metadata.
	if plan == nil {
		return nil
	}
	owned := make([]OutputRole, 0, len(plan.OwnedOutputs))
	for _, r := range plan.OwnedOutputs {
		owned = append(owned, outputRoleToProto(r))
	}
	pkgs := make([]*PackageSummary, 0, len(plan.Packages))
	for _, p := range plan.Packages {
		pkgs = append(pkgs, packageRecordToProto(p))
	}

	// Sort published kernel config entries and provenance deterministically.
	kcfg := make([]*KeyValueEntry, 0, len(plan.PublishedKernelConfig))
	for _, k := range slices.Sorted(maps.Keys(plan.PublishedKernelConfig)) {
		kcfg = append(kcfg, &KeyValueEntry{Key: k, Value: plan.PublishedKernelConfig[k]})
	}
	prov := make([]*ConfigProvenanceEntry, 0, len(plan.Provenance))
	for _, c := range plan.Provenance {
		prov = append(prov, &ConfigProvenanceEntry{
			Symbol:   c.Key,
			Value:    c.EffectiveValue,
			Layer:    c.WinningLayer,
			FilePath: c.WinningFile,
		})
	}
	return &LockedPlanSummary{
		Provider:              providerKindToWorkspace(plan.Provider),
		PlanDigest:            plan.PlanDigest,
		TargetArch:            string(plan.TargetArch),
		TargetAbi:             string(plan.TargetABI),
		BootProtocol:          string(plan.BootProtocol),
		OwnedRoles:            owned,
		Packages:              pkgs,
		KernelRelease:         plan.KernelRelease,
		KernelConfigMode:      kernelConfigModeToProto(plan.KernelConfigMode),
		PublishedKernelConfig: kcfg,
		Reproducible:          plan.Reproducible,
		TrustVerified:         plan.Trust.Verified,
		TrustVerifier:         plan.Trust.Scheme,
		TrustKeyFingerprint:   strings.Join(plan.Trust.KeyIDs, ","),
		ReleaseAuthorized:     false,
		Provenance:            prov,
	}
}

// packageRecordToProto converts one os/sources.PackageRecord to PackageSummary.
func packageRecordToProto(p os_sources.PackageRecord) *PackageSummary {
	return &PackageSummary{
		Name:         p.Name,
		Version:      p.Version,
		Arch:         p.Arch,
		Sha256:       p.SHA256,
		SizeBytes:    p.InstalledSize,
		Role:         outputRoleToProto(p.Role),
		License:      p.License,
		Dependencies: slices.Clone(p.Depends),
	}
}

// comparisonToProto converts an os/sources.ProviderComparison into ProviderComparisonSummary.
func comparisonToProto(comp *os_sources.ProviderComparison) *ProviderComparisonSummary {
	// Skip nil comparisons and copy package addition, removal, and version diffs.
	if comp == nil {
		return nil
	}
	added := make([]*PackageSummary, 0, len(comp.AddedPackages))
	for _, p := range comp.AddedPackages {
		added = append(added, packageRecordToProto(p))
	}
	removed := make([]*PackageSummary, 0, len(comp.RemovedPackages))
	for _, p := range comp.RemovedPackages {
		removed = append(removed, packageRecordToProto(p))
	}
	changed := make([]*PackageVersionDiffEntry, 0, len(comp.ChangedVersions))
	for _, d := range comp.ChangedVersions {
		changed = append(changed, &PackageVersionDiffEntry{
			Name:         d.Name,
			LeftVersion:  d.LeftVersion,
			RightVersion: d.RightVersion,
		})
	}
	return &ProviderComparisonSummary{
		LeftProvider:              providerKindToWorkspace(comp.LeftProvider),
		RightProvider:             providerKindToWorkspace(comp.RightProvider),
		Role:                      outputRoleToProto(comp.Role),
		AddedPackages:             added,
		RemovedPackages:           removed,
		ChangedVersions:           changed,
		SizeDeltaBytes:            comp.SizeDeltaBytes,
		FileCountDelta:            int64(comp.FileCountDelta),
		AddedServices:             slices.Clone(comp.AddedServices),
		RemovedServices:           slices.Clone(comp.RemovedServices),
		AddedLicenses:             slices.Clone(comp.AddedLicenses),
		RemovedLicenses:           slices.Clone(comp.RemovedLicenses),
		ShowLinuxKconfig:          comp.ShowLinuxKconfig,
		OfferSwitchToSourceKernel: comp.OfferSwitchToSourceKernel,
	}
}

// uncarriedToProto converts os/sources.UncarriedSetting records to proto entries.
func uncarriedToProto(items []os_sources.UncarriedSetting) []*UncarriedSettingEntry {
	out := make([]*UncarriedSettingEntry, 0, len(items))
	for _, item := range items {
		out = append(out, &UncarriedSettingEntry{
			Key:    item.Key,
			Value:  item.Value,
			Reason: item.Reason,
		})
	}
	return out
}

// handoffManifestToSnapshot converts a verified os/sources.HandoffManifest into
// a terminal HANDOFF_PHASE_ASSEMBLED HandoffSnapshot and sorted FileOwners.
func handoffManifestToSnapshot(
	handoffID string,
	wsKey string,
	wsRev uint64,
	parentSpaceID string,
	childSpaceID string,
	deviceKey string,
	workerKey string,
	clusterKey string,
	boardAdapter os_workspace.SystemSourceProviderKind,
	manifest *os_sources.HandoffManifest,
	promoted []string,
	ts time.Time,
) (*HandoffSnapshot, []*FileOwnershipSummary) {
	// Convert staged roles and aggregate discovered service units in deterministic role order.
	roleKeys := slices.Sorted(maps.Keys(manifest.Outputs))
	roles := make([]*StagedRoleSummary, 0, len(roleKeys))
	var services []*ServiceUnitSummary
	for _, rk := range roleKeys {
		out := manifest.Outputs[rk]
		roles = append(roles, stagedOutputToProto(out))
		for _, svc := range out.Services {
			services = append(services, &ServiceUnitSummary{
				Name:             svc.Name,
				UnitPath:         svc.Path,
				EnabledByDefault: svc.EnabledByDefault,
				ReconciledAction: svc.ReconciledAction,
			})
		}
	}
	slices.SortFunc(services, func(a, b *ServiceUnitSummary) int {
		return cmp.Or(cmp.Compare(a.GetName(), b.GetName()), cmp.Compare(a.GetUnitPath(), b.GetUnitPath()))
	})

	// Convert licenses, immutable-root reconciliation, and sorted file ownership records.
	licenses := make([]*LicenseSummary, 0, len(manifest.Licenses))
	for _, lic := range manifest.Licenses {
		licPath := ""
		if len(lic.LicenseFiles) > 0 {
			licPath = lic.LicenseFiles[0]
		}
		licenses = append(licenses, &LicenseSummary{
			PackageName: lic.Package,
			Version:     lic.Version,
			Expression:  lic.Expression,
			LicensePath: licPath,
		})
	}
	var recon *ReconciliationSummary
	if r := manifest.Reconciliation; r != nil {
		writable := slices.Sorted(maps.Keys(r.WritableRedirects))
		var violations []string
		if !r.Passed {
			violations = slices.Clone(r.Diagnostics)
		}
		pkgDBPath := ""
		if baseOut := manifest.Outputs[os_sources.OutputRoleBaseRoot]; baseOut != nil {
			pkgDBPath = baseOut.PackageDB.RootRelativePath
		}
		recon = &ReconciliationSummary{
			Passed:             r.Passed,
			InitPolicy:         r.DetectedInitSystem,
			PackageDbPreserved: r.PackageDBVerified,
			PackageDbPath:      pkgDBPath,
			WritablePaths:      writable,
			DisabledServices:   slices.Clone(r.MaskedServices),
			Violations:         violations,
		}
	}
	fileOwners := make([]*FileOwnershipSummary, 0, len(manifest.FileOwners))
	for _, fo := range manifest.FileOwners {
		fileOwners = append(fileOwners, &FileOwnershipSummary{
			Path:          fo.Path,
			Provider:      providerKindToWorkspace(fo.Provider),
			PackageName:   fo.Package,
			Mode:          fo.Mode,
			SizeBytes:     fo.Size,
			Sha256:        fo.SHA256,
			SymlinkTarget: fo.SymlinkTarget,
			IsDir:         fo.IsDir,
		})
	}

	// Build the terminal verified HandoffSnapshot.
	snap := &HandoffSnapshot{
		HandoffId:            handoffID,
		WorkspaceKey:         wsKey,
		WorkspaceRevision:    wsRev,
		ParentSpaceId:        parentSpaceID,
		ChildSpaceId:         childSpaceID,
		DeviceKey:            deviceKey,
		WorkerKey:            workerKey,
		ClusterKey:           clusterKey,
		Phase:                HandoffPhase_HANDOFF_PHASE_ASSEMBLED,
		Verified:             true,
		Board:                manifest.Board,
		BoardAdapterProvider: boardAdapter,
		TargetArch:           string(manifest.TargetArch),
		TargetAbi:            string(manifest.TargetABI),
		BootProtocol:         string(manifest.BootProtocol),
		KernelRelease:        manifest.KernelRelease,
		ManifestDigest:       manifest.ManifestDigest,
		Roles:                roles,
		Licenses:             licenses,
		Services:             services,
		Reconciliation:       recon,
		PromotedTargets:      slices.Clone(promoted),
		UpdatedAt:            timestamppb.New(ts),
		Outcome: &HandoffSnapshot_Assembled{
			Assembled: &HandoffOutcomeAssembled{
				ManifestDigest: manifest.ManifestDigest,
			},
		},
	}
	return snap, fileOwners
}

// stagedOutputToProto converts one os/sources.StagedOutput to StagedRoleSummary.
func stagedOutputToProto(out *os_sources.StagedOutput) *StagedRoleSummary {
	return &StagedRoleSummary{
		Role:                  outputRoleToProto(out.Role),
		Provider:              providerKindToWorkspace(out.Provider),
		CanSupplyBoardAdapter: out.CanSupplyBoardAdapter,
		PlanDigest:            out.PlanDigest,
		UnixfsObjectKey:       out.UnixFSObjectKey,
		UnixfsRootRef:         out.UnixFSRootRef,
		ManifestDigest:        out.ManifestDigest,
		TotalBytes:            out.TotalBytes,
		FileCount:             int64(out.FileCount),
		DetectedArch:          string(out.DetectedArch),
		DetectedAbi:           string(out.DetectedABI),
		BootProtocol:          string(out.BootProtocol),
		KernelRelease:         out.KernelRelease,
		KernelConfigMode:      kernelConfigModeToProto(out.KernelConfigMode),
		DetectedDrivers:       slices.Clone(out.DetectedDrivers),
		DetectedFirmware:      slices.Clone(out.DetectedFirmware),
		PackageDbFormat:       out.PackageDB.Format,
		PackageDbPath:         out.PackageDB.RootRelativePath,
		SandboxIsolated:       out.SandboxIsolated,
		TrustVerified:         out.Trust.Verified,
		ReleaseAuthorized:     false,
	}
}

// isTerminalHandoffPhase reports whether p ends WatchHandoff streaming.
func isTerminalHandoffPhase(p HandoffPhase) bool {
	switch p {
	case HandoffPhase_HANDOFF_PHASE_ASSEMBLED,
		HandoffPhase_HANDOFF_PHASE_FAILED,
		HandoffPhase_HANDOFF_PHASE_INCOMPATIBLE,
		HandoffPhase_HANDOFF_PHASE_ACCESS_DENIED,
		HandoffPhase_HANDOFF_PHASE_STALE:
		return true
	default:
		return false
	}
}
