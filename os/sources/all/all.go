// Package os_sources_all registers all five Spacewave OS system source
// providers (Buildroot, SkiffOS, Debian APT, Gentoo Portage, and Arch Linux).
package os_sources_all

import (
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_arch "github.com/s4wave/spacewave/os/sources/arch"
	os_sources_buildroot "github.com/s4wave/spacewave/os/sources/buildroot"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
	os_sources_gentoo "github.com/s4wave/spacewave/os/sources/gentoo"
	os_sources_skiffos "github.com/s4wave/spacewave/os/sources/skiffos"
)

// NewDefaultRegistry constructs a Registry containing Buildroot, SkiffOS,
// Debian APT, Gentoo Portage, and Arch Linux providers.
func NewDefaultRegistry() (*os_sources.Registry, error) {
	return os_sources.NewRegistry(
		os_sources_buildroot.NewProvider(),
		os_sources_skiffos.NewProvider(),
		os_sources_debian.NewProvider(),
		os_sources_gentoo.NewProvider(),
		os_sources_arch.NewProvider(),
	)
}
