package os_kconfig

// ResolvedSkiffLayer describes one layer in the effective SkiffOS merge order
// with its dependency links and fragment inventory.
type ResolvedSkiffLayer struct {
	// Name identifies the layer or merge stage.
	Name string
	// Origin classifies the layer's stage in the 6-stage SkiffOS pipeline.
	Origin ValueOrigin
	// EffectiveOrder records the 0-based position in the effective merge order.
	EffectiveOrder uint32
	// Dir holds the read-only host directory path when loaded from disk.
	Dir string
	// SourceObjectKey records the pinned source object key when provided.
	SourceObjectKey string
	// SourceRevision records the pinned source revision when provided.
	SourceRevision string
	// Subpath holds the layer's path inside the source tree.
	Subpath string
	// Description holds the layer's metadata/description text.
	Description string
	// DirectDependencies lists effective direct dependencies for this layer.
	DirectDependencies []string
	// RequiredBy lists all consumer layers that depend on this layer in sorted order.
	RequiredBy []string
	// BuildrootFragments holds sorted Buildroot fragment files from this layer.
	BuildrootFragments []FragmentFile
	// KernelFragments holds sorted Linux kernel fragment files from this layer.
	KernelFragments []FragmentFile
	// BusyboxFragments holds sorted BusyBox fragment files from this layer.
	BusyboxFragments []FragmentFile
	// UbootFragments holds sorted U-Boot fragment files from this layer.
	UbootFragments []FragmentFile
	// Cflags holds non-comment target optimization flag snippets from cflags/.
	Cflags []string
	// BuildrootExtDir holds the path to buildroot_ext/ when present.
	BuildrootExtDir string
	// HasBuildrootExt reports whether this layer supplies a buildroot_ext/ directory.
	HasBuildrootExt bool
	// BuildrootPatchesDir holds the path to buildroot_patches/ when present.
	BuildrootPatchesDir string
	// KernelPatchesDir holds the path to kernel_patches/ when present.
	KernelPatchesDir string
	// UbootPatchesDir holds the path to uboot_patches/ when present.
	UbootPatchesDir string
	// RootOverlayDir holds the path to root_overlay/ when present.
	RootOverlayDir string
	// HasRootOverlay reports whether this layer supplies a root_overlay/ directory.
	HasRootOverlay bool
}
