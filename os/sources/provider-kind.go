package os_sources

import (
	"debug/elf"
	"strings"
)

// ProviderKind identifies one supported Linux system source provider.
type ProviderKind string

const (
	// ProviderBuildroot builds directly from a Buildroot defconfig and tree.
	ProviderBuildroot ProviderKind = "buildroot"
	// ProviderSkiffOS composes ordered SkiffOS layers above Buildroot and board
	// boot adapters.
	ProviderSkiffOS ProviderKind = "skiffos"
	// ProviderDebian resolves signed Debian APT snapshots and stages dpkg roots.
	ProviderDebian ProviderKind = "debian"
	// ProviderGentoo resolves pinned Gentoo Portage profiles, USE flags, and
	// binary packages into a Portage VDB root.
	ProviderGentoo ProviderKind = "gentoo"
	// ProviderArch resolves signed Arch pacman sync databases and stages
	// coherent pacman transactions.
	ProviderArch ProviderKind = "arch"
)

// Valid reports whether k is one of the five supported system source providers.
func (k ProviderKind) Valid() bool {
	switch k {
	case ProviderBuildroot, ProviderSkiffOS, ProviderDebian, ProviderGentoo, ProviderArch:
		return true
	default:
		return false
	}
}

// EntryLevel identifies which authoring entry point opened the configuration.
type EntryLevel string

const (
	// EntryLevelBuildroot opens a direct Buildroot configuration without SkiffOS
	// or Spacewave OS init requirements.
	EntryLevelBuildroot EntryLevel = "buildroot"
	// EntryLevelSkiffOS opens a layered SkiffOS workspace composing into Buildroot.
	EntryLevelSkiffOS EntryLevel = "skiffos"
	// EntryLevelSpacewaveOS opens a Spacewave OS machine profile allowing
	// independent boot/kernel and base-root provider selection.
	EntryLevelSpacewaveOS EntryLevel = "spacewave_os"
)

// Valid reports whether e is a recognized authoring entry level.
func (e EntryLevel) Valid() bool {
	switch e {
	case EntryLevelBuildroot, EntryLevelSkiffOS, EntryLevelSpacewaveOS:
		return true
	default:
		return false
	}
}

// OutputRole names one distinct artifact slot in a Spacewave OS handoff.
type OutputRole string

const (
	// OutputRoleBaseRoot supplies the immutable base root filesystem tree.
	OutputRoleBaseRoot OutputRole = "base_root"
	// OutputRoleKernel supplies the Linux kernel image (bzImage, Image, vmlinuz).
	OutputRoleKernel OutputRole = "kernel"
	// OutputRoleModules supplies the matching /lib/modules/<release> tree.
	OutputRoleModules OutputRole = "modules"
	// OutputRoleFirmware supplies required hardware firmware files.
	OutputRoleFirmware OutputRole = "firmware"
	// OutputRoleDeviceTrees supplies board device-tree blobs (.dtb).
	OutputRoleDeviceTrees OutputRole = "device_trees"
	// OutputRoleBootloader supplies board bootloader binaries and config.
	OutputRoleBootloader OutputRole = "bootloader"
	// OutputRoleInitramfsInputs supplies Spacewave initramfs boot inputs.
	OutputRoleInitramfsInputs OutputRole = "initramfs_inputs"
)

// Valid reports whether r is a supported Spacewave OS output role.
func (r OutputRole) Valid() bool {
	switch r {
	case OutputRoleBaseRoot,
		OutputRoleKernel,
		OutputRoleModules,
		OutputRoleFirmware,
		OutputRoleDeviceTrees,
		OutputRoleBootloader,
		OutputRoleInitramfsInputs:
		return true
	default:
		return false
	}
}

// StepSlug returns the lowercase RFC 1123 DNS-label slug for r, safe for
// Forge task names (for example, "base-root", "device-trees", "initramfs-inputs").
func (r OutputRole) StepSlug() string {
	switch r {
	case OutputRoleBaseRoot:
		return "base-root"
	case OutputRoleKernel:
		return "kernel"
	case OutputRoleModules:
		return "modules"
	case OutputRoleFirmware:
		return "firmware"
	case OutputRoleDeviceTrees:
		return "device-trees"
	case OutputRoleBootloader:
		return "bootloader"
	case OutputRoleInitramfsInputs:
		return "initramfs-inputs"
	default:
		return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(string(r))), "_", "-")
	}
}

// IsBoardAdapterRole reports whether r belongs to the board boot adapter layer
// that a root-only distribution provider cannot replace.
func (r OutputRole) IsBoardAdapterRole() bool {
	switch r {
	case OutputRoleFirmware, OutputRoleDeviceTrees, OutputRoleBootloader, OutputRoleInitramfsInputs:
		return true
	default:
		return false
	}
}

// KernelConfigMode describes whether Linux Kconfig editing is available for the
// selected kernel provider.
type KernelConfigMode string

const (
	// KernelConfigModeSourceKconfig indicates a source-built kernel whose Kconfig
	// tree can be edited directly.
	KernelConfigModeSourceKconfig KernelConfigMode = "source_kconfig"
	// KernelConfigModePrebuiltPublished indicates a prebuilt distribution kernel
	// whose published /boot/config-* is inspectable read-only, offering a switch
	// to a source-built kernel if changes are required.
	KernelConfigModePrebuiltPublished KernelConfigMode = "prebuilt_published_config"
	// KernelConfigModePrebuiltOpaque indicates a prebuilt kernel without a
	// published config file.
	KernelConfigModePrebuiltOpaque KernelConfigMode = "prebuilt_opaque"
)

// Arch identifies a canonical target CPU architecture across distributions.
type Arch string

const (
	// ArchAMD64 represents 64-bit x86 (x86_64 / amd64).
	ArchAMD64 Arch = "amd64"
	// ArchARM64 represents 64-bit ARM (aarch64 / arm64).
	ArchARM64 Arch = "arm64"
	// ArchRISCV64 represents 64-bit RISC-V (riscv64).
	ArchRISCV64 Arch = "riscv64"
	// ArchARMHF represents 32-bit hard-float ARM (armhf / armv7h / armv7a).
	ArchARMHF Arch = "armhf"
)

// NormalizeArch converts distribution-specific architecture spellings into a
// canonical Arch value.
func NormalizeArch(raw string) (Arch, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "amd64", "x86_64", "x86-64", "x64":
		return ArchAMD64, true
	case "arm64", "aarch64":
		return ArchARM64, true
	case "riscv64":
		return ArchRISCV64, true
	case "armhf", "armv7h", "armv7a", "armv7l", "arm":
		return ArchARMHF, true
	default:
		return "", false
	}
}

// Valid reports whether a is a known canonical architecture.
func (a Arch) Valid() bool {
	_, ok := NormalizeArch(string(a))
	return ok
}

// ELFMachine returns the expected ELF e_machine header constant for a.
func (a Arch) ELFMachine() elf.Machine {
	switch a {
	case ArchAMD64:
		return elf.EM_X86_64
	case ArchARM64:
		return elf.EM_AARCH64
	case ArchRISCV64:
		return elf.EM_RISCV
	case ArchARMHF:
		return elf.EM_ARM
	default:
		return elf.EM_NONE
	}
}

// DebianArch returns the Debian architecture spelling for a.
func (a Arch) DebianArch() string {
	switch a {
	case ArchAMD64:
		return "amd64"
	case ArchARM64:
		return "arm64"
	case ArchRISCV64:
		return "riscv64"
	case ArchARMHF:
		return "armhf"
	default:
		return ""
	}
}

// ArchLinuxArch returns the Arch Linux pacman architecture spelling for a.
func (a Arch) ArchLinuxArch() string {
	switch a {
	case ArchAMD64:
		return "x86_64"
	case ArchARM64:
		return "aarch64"
	case ArchRISCV64:
		return "riscv64"
	case ArchARMHF:
		return "armv7h"
	default:
		return ""
	}
}

// GentooArch returns the Gentoo keyword architecture spelling for a.
func (a Arch) GentooArch() string {
	switch a {
	case ArchAMD64:
		return "amd64"
	case ArchARM64:
		return "arm64"
	case ArchRISCV64:
		return "riscv"
	case ArchARMHF:
		return "arm"
	default:
		return ""
	}
}

// UserspaceABI identifies the target C library and dynamic linker ABI.
type UserspaceABI string

const (
	// ABIGlibc represents GNU libc dynamic or static userspace (ld-linux-*).
	ABIGlibc UserspaceABI = "glibc"
	// ABIMusl represents musl libc userspace (ld-musl-*).
	ABIMusl UserspaceABI = "musl"
	// ABIStatic represents fully static binaries compatible with either libc root.
	ABIStatic UserspaceABI = "static"
)

// Valid reports whether u is a supported userspace ABI.
func (u UserspaceABI) Valid() bool {
	switch u {
	case ABIGlibc, ABIMusl, ABIStatic:
		return true
	default:
		return false
	}
}

// BootProtocol identifies how the target board boots the Linux kernel and
// Spacewave initramfs.
type BootProtocol string

const (
	// BootProtocolBIOSBzImage boots an x86 bzImage with direct or BIOS loader.
	BootProtocolBIOSBzImage BootProtocol = "bios_bzimage"
	// BootProtocolEFI boots a UEFI kernel or UKI with ESP layout.
	BootProtocolEFI BootProtocol = "efi"
	// BootProtocolUBoot boots via U-Boot extlinux/FIT/boot.scr.
	BootProtocolUBoot BootProtocol = "uboot"
	// BootProtocolRPiFirmware boots via Raspberry Pi VideoCore firmware + config.txt.
	BootProtocolRPiFirmware BootProtocol = "rpi_firmware"
)

// Valid reports whether b is a supported board boot protocol.
func (b BootProtocol) Valid() bool {
	switch b {
	case BootProtocolBIOSBzImage, BootProtocolEFI, BootProtocolUBoot, BootProtocolRPiFirmware:
		return true
	default:
		return false
	}
}
