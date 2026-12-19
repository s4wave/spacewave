package os_sources

// PackageDBSpec describes the native package database preserved inside a staged
// immutable root tree.
type PackageDBSpec struct {
	// Format identifies the database format ("dpkg", "portage-vdb", "pacman",
	// "buildroot-manifest").
	Format string
	// RootRelativePath is the directory or file path inside the staged root
	// (for example, "var/lib/dpkg", "var/db/pkg", "var/lib/pacman/local").
	RootRelativePath string
	// EntryCount is the number of package records written to the database.
	EntryCount int
}
