package os_sources

import (
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// TargetProfile defines the machine hardware, boot protocol, driver, firmware,
// ABI, and output-ownership contract that staged system sources must satisfy.
type TargetProfile struct {
	// Name identifies the target profile (for example, "qemu-x64-debian-root").
	Name string
	// Board identifies the target board (for example, "intel/x64,virt/qemu").
	Board string
	// EntryLevel selects whether this is a direct Buildroot, SkiffOS, or full
	// Spacewave OS profile.
	EntryLevel EntryLevel
	// Arch is the required canonical CPU architecture.
	Arch Arch
	// UserspaceABI is the required userspace C library ABI.
	UserspaceABI UserspaceABI
	// BootProtocol is the required board boot protocol.
	BootProtocol BootProtocol
	// RequireS4FS enforces that the selected kernel or module tree provides s4fs.
	RequireS4FS bool
	// RequiredDrivers lists early storage or platform drivers that must be built
	// into the kernel or present as matching modules (for example, "virtio_blk",
	// "ext4").
	RequiredDrivers []string
	// RequiredFirmware lists firmware relative paths under lib/firmware or the
	// firmware output tree that must be present for the board.
	RequiredFirmware []string
	// RequiredOutputs lists the OutputRoles that must be supplied before handoff
	// assembly succeeds.
	RequiredOutputs []OutputRole
	// OutputOwners assigns exactly one ProviderKind to each OutputRole.
	OutputOwners map[OutputRole]ProviderKind
	// BoardAdapter names the board-capable provider owning firmware, loader, and
	// initramfs integration (for example, ProviderSkiffOS or ProviderBuildroot).
	BoardAdapter ProviderKind
	// RootPolicy governs immutable root, persistent /data, and init/service
	// reconciliation.
	RootPolicy ImmutableRootPolicy
}

// DefaultQEMUX64Profile returns the canonical Spacewave OS QEMU x86_64 profile
// used to compare direct Buildroot, SkiffOS, Debian, Gentoo, and Arch sources
// with a fixed machine contract.
func DefaultQEMUX64Profile(rootProvider, kernelProvider ProviderKind) *TargetProfile {
	return &TargetProfile{
		Name:            "qemu-x64",
		Board:           "intel/x64,virt/qemu",
		EntryLevel:      EntryLevelSpacewaveOS,
		Arch:            ArchAMD64,
		UserspaceABI:    ABIGlibc,
		BootProtocol:    BootProtocolBIOSBzImage,
		RequireS4FS:     true,
		RequiredDrivers: []string{"virtio_blk", "ext4"},
		RequiredOutputs: []OutputRole{
			OutputRoleBaseRoot,
			OutputRoleKernel,
			OutputRoleModules,
			OutputRoleBootloader,
			OutputRoleInitramfsInputs,
		},
		OutputOwners: map[OutputRole]ProviderKind{
			OutputRoleBaseRoot:        rootProvider,
			OutputRoleKernel:          kernelProvider,
			OutputRoleModules:         kernelProvider,
			OutputRoleBootloader:      ProviderSkiffOS,
			OutputRoleInitramfsInputs: ProviderSkiffOS,
		},
		BoardAdapter: ProviderSkiffOS,
		RootPolicy:   DefaultImmutableRootPolicy(),
	}
}

// Validate checks that every required target constraint, output role, and
// provider assignment in p is well-formed.
func (p *TargetProfile) Validate() error {
	// Require non-nil profile with valid entry level, architecture, ABI, and boot protocol.
	if p == nil {
		return errors.Wrap(ErrInvalidPin, "target profile is nil")
	}
	if strings.TrimSpace(p.Name) == "" {
		return errors.Wrap(ErrInvalidPin, "target profile name is required")
	}
	if !p.EntryLevel.Valid() {
		return errors.Wrapf(ErrInvalidPin, "invalid entry level %q", p.EntryLevel)
	}
	if !p.Arch.Valid() {
		return errors.Wrapf(ErrArchMismatch, "invalid target arch %q", p.Arch)
	}
	if !p.UserspaceABI.Valid() {
		return errors.Wrapf(ErrABIMismatch, "invalid target ABI %q", p.UserspaceABI)
	}
	if !p.BootProtocol.Valid() {
		return errors.Wrapf(ErrBootProtocolMismatch, "invalid boot protocol %q", p.BootProtocol)
	}

	// Verify required outputs and assigned provider owners.
	if len(p.RequiredOutputs) == 0 {
		return errors.Wrap(ErrMissingRequiredOutput, "target profile must declare required outputs")
	}
	for _, role := range p.RequiredOutputs {
		if !role.Valid() {
			return errors.Wrapf(ErrInvalidPin, "unknown required output role %q", role)
		}
		owner, ok := p.OutputOwners[role]
		if !ok || !owner.Valid() {
			return errors.Wrapf(ErrMissingRequiredOutput, "required role %q has no valid provider owner", role)
		}
	}
	for role, owner := range p.OutputOwners {
		if !role.Valid() {
			return errors.Wrapf(ErrInvalidPin, "unknown owned output role %q", role)
		}
		if !owner.Valid() {
			return errors.Wrapf(ErrInvalidPin, "invalid provider %q for role %q", owner, role)
		}
	}

	// Spacewave OS profiles must designate a valid board adapter provider.
	if p.EntryLevel == EntryLevelSpacewaveOS && !p.BoardAdapter.Valid() {
		return errors.Wrap(ErrRootOnlyBoardReplace, "spacewave_os profile requires a valid board adapter provider")
	}
	return nil
}

// RequiresRole reports whether role is listed in p.RequiredOutputs.
func (p *TargetProfile) RequiresRole(role OutputRole) bool {
	return p != nil && slices.Contains(p.RequiredOutputs, role)
}
