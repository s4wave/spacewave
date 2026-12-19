package os_sources

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// LockedPlan is the immutable, reproducible resolution output produced by a
// provider before any Forge Sandbox staging begins.
type LockedPlan struct {
	// Provider identifies the provider that resolved this plan.
	Provider ProviderKind
	// EntryLevel records the authoring entry point.
	EntryLevel EntryLevel
	// TargetArch is the canonical target architecture this plan was solved for.
	TargetArch Arch
	// TargetABI is the canonical userspace ABI this plan was solved for.
	TargetABI UserspaceABI
	// BootProtocol is the target boot protocol when boot outputs are owned.
	BootProtocol BootProtocol
	// OwnedOutputs lists the OutputRoles this plan will stage.
	OwnedOutputs []OutputRole
	// Pins holds the pinned repository snapshots, artifacts, and configs.
	Pins SourcePin
	// Trust holds the cryptographic verification evidence for resolved metadata.
	Trust TrustEvidence
	// Packages lists resolved packages in deterministic topological install order.
	Packages []PackageRecord
	// KernelRelease holds the resolved Linux kernel release string when this plan
	// supplies kernel or module outputs.
	KernelRelease string
	// KernelConfigMode records whether Linux Kconfig is editable or prebuilt.
	KernelConfigMode KernelConfigMode
	// PublishedKernelConfig holds published kernel config options (CONFIG_* ->
	// value) when available from a source build or prebuilt kernel package.
	PublishedKernelConfig map[string]string
	// Reproducible indicates deterministic timestamps, sorting, and offline staging.
	Reproducible bool
	// PlanDigest is the deterministic SHA-256 hex digest of this locked plan.
	PlanDigest string
	// Provenance holds optional layer-override provenance (populated by SkiffOS).
	Provenance []ConfigProvenance
}

// Validate checks that a LockedPlan is pinned, cryptographically verified,
// non-empty, and carries a matching deterministic PlanDigest.
func (p *LockedPlan) Validate() error {
	// Require valid provider, architecture, ABI, and at least one owned output.
	if p == nil {
		return errors.Wrap(ErrInvalidPin, "locked plan is nil")
	}
	if !p.Provider.Valid() {
		return errors.Wrapf(ErrInvalidPin, "invalid provider %q", p.Provider)
	}
	if !p.TargetArch.Valid() {
		return errors.Wrapf(ErrArchMismatch, "invalid target arch %q", p.TargetArch)
	}
	if !p.TargetABI.Valid() {
		return errors.Wrapf(ErrABIMismatch, "invalid target ABI %q", p.TargetABI)
	}
	if len(p.OwnedOutputs) == 0 {
		return errors.Wrap(ErrMissingRequiredOutput, "locked plan owns no output roles")
	}

	// Enforce cryptographic trust verification before staging can proceed.
	if !p.Trust.Verified {
		return errors.Wrapf(ErrUntrustedSignature, "provider %s locked plan lacks verified trust evidence", p.Provider)
	}
	if p.Trust.ReleaseAuthorized {
		return errors.Wrap(ErrUntrustedSignature, "source verification must never set ReleaseAuthorized")
	}

	// Verify deterministic plan digest is present and matches computed content.
	expected := p.ComputeDigest()
	if strings.TrimSpace(p.PlanDigest) == "" || p.PlanDigest != expected {
		return errors.Wrapf(ErrDigestMismatch, "locked plan digest mismatch: got %q want %q", p.PlanDigest, expected)
	}
	return nil
}

// ComputeDigest computes a canonical SHA-256 hex digest over all pinned inputs,
// owned outputs, resolved packages, and kernel config in p.
func (p *LockedPlan) ComputeDigest() string {
	// Hash provider identity, entry level, and target platform metadata.
	h := sha256.New()
	write := func(k, v string) {
		_, _ = h.Write([]byte(k + "=" + v + "\x00"))
	}
	write("provider", string(p.Provider))
	write("entry", string(p.EntryLevel))
	write("arch", string(p.TargetArch))
	write("abi", string(p.TargetABI))

	// Hash boot protocol, kernel metadata, reproducibility, and sorted owned roles.
	write("boot", string(p.BootProtocol))
	write("krel", p.KernelRelease)
	write("kmode", string(p.KernelConfigMode))
	write("repro", strconv.FormatBool(p.Reproducible))
	roles := slices.Clone(p.OwnedOutputs)
	slices.Sort(roles)
	for _, r := range roles {
		write("role", string(r))
	}

	// Hash pinned snapshots and config/toolchain digests.
	write("cfg_digest", p.Pins.ConfigDigest)
	write("toolchain", p.Pins.ToolchainPin)
	write("container", p.Pins.ContainerImageDigest)
	snaps := slices.Clone(p.Pins.Snapshots)
	slices.SortFunc(snaps, func(a, b RepoSnapshotPin) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Revision, b.Revision))
	})
	for _, s := range snaps {
		write("snap", s.Name+"|"+s.Suite+"|"+s.Component+"|"+s.Revision+"|"+s.MetadataDigest)
	}

	// Hash packages in their resolved topological order.
	for _, pkg := range p.Packages {
		write("pkg", pkg.Name+"|"+pkg.Version+"|"+pkg.Arch+"|"+pkg.SHA256+"|"+string(pkg.Role))
	}
	return hex.EncodeToString(h.Sum(nil))
}
