package os_kconfig

// LayerSpec selects one requested SkiffOS layer along with optional source pins
// and dependency overrides.
type LayerSpec struct {
	// Name identifies the SkiffOS layer (for example, "intel/x64" or "virt/qemu").
	Name string
	// AddedDependencies appends explicit dependency layer names beyond metadata/dependencies.
	AddedDependencies []string
	// RemovedDependencies suppresses named dependencies from metadata/dependencies.
	RemovedDependencies []string
	// SourceObjectKey names the Space object supplying this layer when pinned.
	SourceObjectKey string
	// SourceRevision pins the commit SHA or content digest for SourceObjectKey.
	SourceRevision string
	// Subpath selects the directory inside SourceObjectKey when non-empty.
	Subpath string
}
