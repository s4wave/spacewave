package os_sources

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// HandoffManifest is the single typed Spacewave OS assembly contract produced
// from independently selected boot/kernel and base-root source providers.
type HandoffManifest struct {
	// ProfileName identifies the target machine profile.
	ProfileName string
	// Board identifies the target hardware or virtual board.
	Board string
	// TargetArch is the verified canonical CPU architecture.
	TargetArch Arch
	// TargetABI is the verified canonical userspace ABI.
	TargetABI UserspaceABI
	// BootProtocol is the verified board boot protocol.
	BootProtocol BootProtocol
	// KernelRelease is the verified matching kernel and module release string.
	KernelRelease string
	// Outputs maps each OutputRole to its verified, uniquely owned StagedOutput.
	Outputs map[OutputRole]*StagedOutput
	// TrustByProvider records verified source trust evidence per provider.
	TrustByProvider map[ProviderKind]TrustEvidence
	// Licenses aggregates sorted license records across all providers.
	Licenses []LicenseRecord
	// FileOwners aggregates sorted non-colliding file ownership across providers.
	FileOwners []FileOwnership
	// Reconciliation holds the verified immutable-root reconciliation report.
	Reconciliation *ReconciliationReport
	// ManifestDigest is the deterministic SHA-256 hex digest of the assembled handoff.
	ManifestDigest string
}

// AssembleHandoff validates every output against profile and produces a single
// immutable HandoffManifest. It fails closed on missing required outputs,
// duplicate owners, path collisions, root-only board replacement, arch/ABI
// mismatch, kernel/module release mismatch, missing s4fs or storage drivers,
// missing firmware, or failed immutable-root reconciliation.
func AssembleHandoff(profile *TargetProfile, outputs []*StagedOutput) (*HandoffManifest, error) {
	// Validate the target profile and index outputs with duplicate-owner checks.
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	byRole, err := indexVerifiedOutputs(profile, outputs)
	if err != nil {
		return nil, err
	}

	// Verify target architecture, userspace ABI, boot protocol, and kernel/module parity.
	kernelRelease, err := verifyTargetCompatibility(profile, byRole)
	if err != nil {
		return nil, err
	}

	// Verify required drivers (including s4fs) and board firmware presence.
	if err := verifyDriversAndFirmware(profile, byRole); err != nil {
		return nil, err
	}

	// Verify zero filesystem path collisions across distinct providers and reconcile base root.
	fileOwners, err := collectNonCollidingOwners(byRole)
	if err != nil {
		return nil, err
	}
	reconcile, err := verifyBaseRootReconciliation(profile, byRole)
	if err != nil {
		return nil, err
	}

	// Aggregate licenses and trust evidence, then freeze the deterministic handoff digest.
	return buildFinalHandoff(profile, byRole, kernelRelease, fileOwners, reconcile), nil
}

// indexVerifiedOutputs validates each StagedOutput, checks role ownership,
// blocks root-only providers from claiming board adapter roles, and ensures
// every required output role is present.
func indexVerifiedOutputs(profile *TargetProfile, outputs []*StagedOutput) (map[OutputRole]*StagedOutput, error) {
	// Validate every staged output and detect duplicate role owners.
	byRole := make(map[OutputRole]*StagedOutput, len(outputs))
	for _, out := range outputs {
		if err := out.Validate(); err != nil {
			return nil, err
		}
		if prev, exists := byRole[out.Role]; exists {
			return nil, errors.Wrapf(ErrDuplicateOwner, "role %s claimed by both %s and %s", out.Role, prev.Provider, out.Provider)
		}
		if out.Role.IsBoardAdapterRole() && !out.CanSupplyBoardAdapter {
			return nil, errors.Wrapf(ErrRootOnlyBoardReplace, "provider %s cannot claim board adapter role %s", out.Provider, out.Role)
		}
		if expectedOwner, assigned := profile.OutputOwners[out.Role]; assigned && expectedOwner != out.Provider {
			return nil, errors.Wrapf(ErrDuplicateOwner, "role %s owned by %s in profile but staged by %s", out.Role, expectedOwner, out.Provider)
		}
		byRole[out.Role] = out
	}

	// Confirm every required output role declared by profile is present.
	for _, reqRole := range profile.RequiredOutputs {
		if _, ok := byRole[reqRole]; !ok {
			return nil, errors.Wrapf(ErrMissingRequiredOutput, "required output role %s is missing", reqRole)
		}
	}
	return byRole, nil
}

// verifyTargetCompatibility enforces architecture, userspace ABI, boot
// protocol, and kernel-to-module release compatibility across all outputs.
func verifyTargetCompatibility(profile *TargetProfile, byRole map[OutputRole]*StagedOutput) (string, error) {
	// Check every output's detected architecture, ABI, and boot protocol.
	for role, out := range byRole {
		if out.DetectedArch != "" && out.DetectedArch != profile.Arch {
			return "", errors.Wrapf(ErrArchMismatch, "role %s (%s) has arch %s, want %s", role, out.Provider, out.DetectedArch, profile.Arch)
		}
		if role == OutputRoleBaseRoot && out.DetectedABI != "" && out.DetectedABI != ABIStatic && out.DetectedABI != profile.UserspaceABI {
			return "", errors.Wrapf(ErrABIMismatch, "base_root (%s) has ABI %s, want %s", out.Provider, out.DetectedABI, profile.UserspaceABI)
		}
		if role == OutputRoleBootloader && out.BootProtocol != "" && out.BootProtocol != profile.BootProtocol {
			return "", errors.Wrapf(ErrBootProtocolMismatch, "bootloader (%s) uses %s, want %s", out.Provider, out.BootProtocol, profile.BootProtocol)
		}
	}

	// Check kernel and module release compatibility when either or both are present.
	kernelOut := byRole[OutputRoleKernel]
	modOut := byRole[OutputRoleModules]
	krel := ""
	if kernelOut != nil {
		krel = strings.TrimSpace(kernelOut.KernelRelease)
	}
	if modOut != nil {
		mrel := strings.TrimSpace(modOut.KernelRelease)
		if krel != "" && mrel != "" && krel != mrel {
			return "", errors.Wrapf(ErrKernelModuleMismatch, "kernel release %q does not match modules release %q", krel, mrel)
		}
		if krel == "" {
			krel = mrel
		}
	}
	if kernelOut != nil && modOut != nil && krel == "" {
		return "", errors.Wrap(ErrKernelModuleMismatch, "kernel and modules outputs missing release version")
	}
	return krel, nil
}

// verifyDriversAndFirmware checks s4fs, required early-storage drivers, and
// board-required firmware blobs across kernel, module, and firmware outputs.
func verifyDriversAndFirmware(profile *TargetProfile, byRole map[OutputRole]*StagedOutput) error {
	// Helper checking whether any kernel/modules/root output provides a driver.
	hasDriver := func(name string) bool {
		for _, role := range []OutputRole{OutputRoleKernel, OutputRoleModules, OutputRoleBaseRoot} {
			if out := byRole[role]; out != nil && out.HasDriver(name) {
				return true
			}
		}
		return false
	}

	// Enforce s4fs driver support when required by the target profile.
	if profile.RequireS4FS && !hasDriver("s4fs") {
		return errors.Wrap(ErrMissingS4FS, "selected kernel/modules lack s4fs driver; switch to a compatible kernel build")
	}

	// Enforce every required early-storage or board driver.
	for _, drv := range profile.RequiredDrivers {
		if !hasDriver(drv) {
			return errors.Wrapf(ErrMissingDriver, "selected kernel/modules lack required driver %q", drv)
		}
	}

	// Enforce every required board firmware blob across firmware and base_root outputs.
	fwSet := make(map[string]struct{})
	for _, role := range []OutputRole{OutputRoleFirmware, OutputRoleBaseRoot, OutputRoleModules} {
		out := byRole[role]
		if out == nil {
			continue
		}
		for _, fw := range out.DetectedFirmware {
			fwSet[strings.TrimPrefix(fw, "/")] = struct{}{}
		}
	}
	for _, reqFW := range profile.RequiredFirmware {
		clean := strings.TrimPrefix(strings.TrimSpace(reqFW), "/")
		if _, ok := fwSet[clean]; !ok {
			if _, okWithPrefix := fwSet["lib/firmware/"+clean]; !okWithPrefix {
				return errors.Wrapf(ErrMissingFirmware, "required board firmware %q is absent", reqFW)
			}
		}
	}
	return nil
}

// collectNonCollidingOwners merges FileOwnership across all outputs and fails
// closed if two distinct providers claim the same non-directory file path.
func collectNonCollidingOwners(byRole map[OutputRole]*StagedOutput) ([]FileOwnership, error) {
	// Walk outputs in deterministic role order to detect cross-provider collisions.
	roles := make([]OutputRole, 0, len(byRole))
	for r := range byRole {
		roles = append(roles, r)
	}
	slices.Sort(roles)
	seen := make(map[string]FileOwnership)
	for _, role := range roles {
		out := byRole[role]
		for _, fo := range out.FileOwners {
			clean := strings.TrimPrefix(strings.TrimSpace(fo.Path), "/")
			if clean == "" {
				continue
			}
			fo.Path = clean
			prev, exists := seen[clean]
			if !exists {
				seen[clean] = fo
				continue
			}
			if prev.IsDir && fo.IsDir {
				continue
			}
			if prev.Provider != fo.Provider || prev.SHA256 != fo.SHA256 || prev.SymlinkTarget != fo.SymlinkTarget {
				return nil, errors.Wrapf(
					ErrPathCollision,
					"path %q claimed by %s (%s) and %s (%s)",
					clean,
					prev.Provider,
					prev.Package,
					fo.Provider,
					fo.Package,
				)
			}
		}
	}

	// Return merged ownership records sorted by clean path.
	merged := make([]FileOwnership, 0, len(seen))
	for _, fo := range seen {
		merged = append(merged, fo)
	}
	slices.SortFunc(merged, func(a, b FileOwnership) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return merged, nil
}

// verifyBaseRootReconciliation runs or confirms Spacewave OS immutable-root
// reconciliation on the base_root output when present.
func verifyBaseRootReconciliation(profile *TargetProfile, byRole map[OutputRole]*StagedOutput) (*ReconciliationReport, error) {
	// Return early when base_root is absent or already reconciled and verified.
	base := byRole[OutputRoleBaseRoot]
	if base == nil {
		return nil, nil
	}
	if base.Reconciliation != nil && base.Reconciliation.Passed {
		return base.Reconciliation, nil
	}
	return ReconcileRootEntries(profile.RootPolicy, base.FileOwners, base.Services, base.PackageDB)
}

// buildFinalHandoff constructs the sorted, content-hashed HandoffManifest.
func buildFinalHandoff(
	profile *TargetProfile,
	byRole map[OutputRole]*StagedOutput,
	kernelRelease string,
	fileOwners []FileOwnership,
	reconcile *ReconciliationReport,
) *HandoffManifest {
	// Aggregate trust evidence per provider and sorted license records.
	trustByProvider := make(map[ProviderKind]TrustEvidence)
	var licenses []LicenseRecord
	roles := make([]OutputRole, 0, len(byRole))
	for r := range byRole {
		roles = append(roles, r)
	}
	slices.Sort(roles)
	for _, r := range roles {
		out := byRole[r]
		trustByProvider[out.Provider] = out.Trust
		licenses = append(licenses, out.Licenses...)
	}
	slices.SortFunc(licenses, func(a, b LicenseRecord) int {
		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Version, b.Version))
	})

	// Hash target profile identity and verified compatibility parameters.
	h := sha256.New()
	write := func(k, v string) {
		_, _ = h.Write([]byte(k + "=" + v + "\x00"))
	}
	write("profile", profile.Name)
	write("board", profile.Board)
	write("arch", string(profile.Arch))
	write("abi", string(profile.UserspaceABI))
	write("boot", string(profile.BootProtocol))

	// Hash kernel release and each staged output in deterministic role order.
	write("krel", kernelRelease)
	for _, r := range roles {
		out := byRole[r]
		write("out", string(r)+"|"+string(out.Provider)+"|"+out.UnixFSRootRef+"|"+out.ManifestDigest)
	}
	return &HandoffManifest{
		ProfileName:     profile.Name,
		Board:           profile.Board,
		TargetArch:      profile.Arch,
		TargetABI:       profile.UserspaceABI,
		BootProtocol:    profile.BootProtocol,
		KernelRelease:   kernelRelease,
		Outputs:         byRole,
		TrustByProvider: trustByProvider,
		Licenses:        licenses,
		FileOwners:      fileOwners,
		Reconciliation:  reconcile,
		ManifestDigest:  hex.EncodeToString(h.Sum(nil)),
	}
}
