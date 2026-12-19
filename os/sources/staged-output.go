package os_sources

import (
	"cmp"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// StagedOutput is the verified UnixFS artifact produced by one provider for one
// Spacewave OS output role inside a Forge Sandbox.
type StagedOutput struct {
	// Provider identifies which system source provider staged this artifact.
	Provider ProviderKind
	// Role identifies which Spacewave OS output role this artifact fulfills.
	Role OutputRole
	// CanSupplyBoardAdapter records whether the staging provider is capable of
	// acting as a board boot adapter.
	CanSupplyBoardAdapter bool
	// PlanDigest links back to the frozen LockedPlan that produced this output.
	PlanDigest string
	// UnixFSObjectKey is the Space World object key where the staged tree lives.
	UnixFSObjectKey string
	// UnixFSRootRef is the marshaled content-addressed UnixFS root BlockRef.
	UnixFSRootRef string
	// ManifestDigest is the deterministic SHA-256 hex digest of all staged files.
	ManifestDigest string
	// TotalBytes is the sum of all staged regular file sizes in bytes.
	TotalBytes int64
	// FileCount is the number of non-directory entries staged in the UnixFS tree.
	FileCount int
	// DetectedArch is the architecture confirmed by ELF or kernel inspection.
	DetectedArch Arch
	// DetectedABI is the userspace ABI confirmed by ELF PT_INTERP or toolchain.
	DetectedABI UserspaceABI
	// BootProtocol is the boot protocol supported when Role is a boot output.
	BootProtocol BootProtocol
	// KernelRelease is the kernel release string detected in kernel or modules.
	KernelRelease string
	// KernelConfigMode records whether Linux Kconfig is editable or prebuilt.
	KernelConfigMode KernelConfigMode
	// KernelConfig holds parsed kernel config options (CONFIG_* -> value).
	KernelConfig map[string]string
	// DetectedDrivers lists kernel drivers found built-in or as .ko modules.
	DetectedDrivers []string
	// DetectedFirmware lists firmware relative paths staged in this output.
	DetectedFirmware []string
	// Packages lists the resolved packages included in this staged output.
	Packages []PackageRecord
	// PackageDB describes the native package database preserved in this output.
	PackageDB PackageDBSpec
	// Licenses lists all package license records for this output.
	Licenses []LicenseRecord
	// Services lists init services discovered inside this output.
	Services []ServiceUnit
	// FileOwners lists every staged file/directory/symlink with package ownership.
	FileOwners []FileOwnership
	// Trust records verified cryptographic provenance for this staged output.
	Trust TrustEvidence
	// Reconciliation records immutable-root reconciliation for base_root outputs.
	Reconciliation *ReconciliationReport
	// SandboxIsolated is true only when staged inside an isolated Forge Sandbox
	// without mounting host /.
	SandboxIsolated bool
}

// Validate checks that a StagedOutput is non-empty, sandbox-isolated,
// cryptographically verified, and carries a valid UnixFS reference.
func (o *StagedOutput) Validate() error {
	// Validate provider, role, and sandbox isolation guarantees.
	if o == nil {
		return errors.Wrap(ErrMissingRequiredOutput, "staged output is nil")
	}
	if !o.Provider.Valid() {
		return errors.Wrapf(ErrInvalidPin, "invalid provider %q", o.Provider)
	}
	if !o.Role.Valid() {
		return errors.Wrapf(ErrInvalidPin, "invalid output role %q", o.Role)
	}
	if !o.SandboxIsolated {
		return errors.Wrapf(ErrHostRootForbidden, "provider %s role %s was not staged in an isolated sandbox", o.Provider, o.Role)
	}

	// Enforce cryptographic trust and UnixFS artifact presence.
	if !o.Trust.Verified {
		return errors.Wrapf(ErrUntrustedSignature, "provider %s role %s lacks verified trust evidence", o.Provider, o.Role)
	}
	if o.Trust.ReleaseAuthorized {
		return errors.Wrap(ErrUntrustedSignature, "staged source output must never set ReleaseAuthorized")
	}
	if strings.TrimSpace(o.UnixFSRootRef) == "" {
		return errors.Wrapf(ErrMissingRequiredOutput, "provider %s role %s missing UnixFS root ref", o.Provider, o.Role)
	}
	if strings.TrimSpace(o.ManifestDigest) == "" {
		return errors.Wrapf(ErrDigestMismatch, "provider %s role %s missing manifest digest", o.Provider, o.Role)
	}
	return nil
}

// HasDriver reports whether driverName (normalized without dashes/underscores)
// is present in o.DetectedDrivers or enabled (=y or =m) in o.KernelConfig.
func (o *StagedOutput) HasDriver(driverName string) bool {
	// Check normalized module/driver names first.
	want := normalizeDriverName(driverName)
	if want == "" {
		return false
	}
	for _, d := range o.DetectedDrivers {
		if normalizeDriverName(d) == want {
			return true
		}
	}

	// Fall back to CONFIG_<DRIVER> or CONFIG_<DRIVER>_FS (=y or =m) in KernelConfig.
	upper := strings.ToUpper(want)
	for _, cfgKey := range []string{"CONFIG_" + upper, "CONFIG_" + upper + "_FS"} {
		val := strings.TrimSpace(o.KernelConfig[cfgKey])
		if val == "y" || val == "m" {
			return true
		}
	}
	return false
}

// FindOwnedPath returns the FileOwnership record for relPath when present.
func (o *StagedOutput) FindOwnedPath(relPath string) (FileOwnership, bool) {
	// Binary search first for sorted ownership slices, then fall back to scan.
	clean := strings.TrimPrefix(strings.TrimSpace(relPath), "/")
	idx, ok := slices.BinarySearchFunc(o.FileOwners, clean, func(f FileOwnership, target string) int {
		return cmp.Compare(strings.TrimPrefix(f.Path, "/"), target)
	})
	if ok {
		return o.FileOwners[idx], true
	}
	for _, f := range o.FileOwners {
		if strings.TrimPrefix(f.Path, "/") == clean {
			return f, true
		}
	}
	return FileOwnership{}, false
}

// normalizeDriverName canonicalizes Linux kernel module names by lowercasing
// and converting hyphens to underscores.
func normalizeDriverName(name string) string {
	// Strip compressed or raw .ko suffixes and unify hyphen/underscore separators.
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.TrimSuffix(s, ".ko.zst")
	s = strings.TrimSuffix(s, ".ko.xz")
	s = strings.TrimSuffix(s, ".ko.gz")
	s = strings.TrimSuffix(s, ".ko")
	return strings.ReplaceAll(s, "-", "_")
}
