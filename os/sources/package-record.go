package os_sources

// PackageRecord describes one resolved package in deterministic install order.
type PackageRecord struct {
	// Name is the distribution package name (for example, "coreutils" or
	// "sys-apps/busybox").
	Name string
	// Version is the resolved package version.
	Version string
	// Arch is the package architecture string (including "all"/"any" when
	// architecture-independent).
	Arch string
	// Filename is the relative archive path inside the repository snapshot.
	Filename string
	// SHA256 is the verified lowercase hex SHA-256 digest of the package archive.
	SHA256 string
	// InstalledSize is the installed size in bytes reported by package metadata.
	InstalledSize int64
	// Depends lists direct resolved dependency package names.
	Depends []string
	// Provides lists virtual packages supplied by this package.
	Provides []string
	// License is the declared license expression.
	License string
	// Role hints whether this package supplies base root, kernel, modules, or
	// firmware artifacts.
	Role OutputRole
	// USEFlags records active USE flags for Gentoo packages.
	USEFlags []string
	// ProvenanceLayer records the originating SkiffOS layer when composed.
	ProvenanceLayer string
}
