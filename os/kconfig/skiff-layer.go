package os_kconfig

// SkiffLayer holds the read-only metadata and fragment inventory discovered for
// one SkiffOS layer or merge stage directory.
type SkiffLayer struct {
	// Name identifies the layer or merge stage (for example, "virt/qemu").
	Name string
	// Dir holds the absolute read-only directory path on disk.
	Dir string
	// Subpath holds the slash-normalized path relative to the SkiffOS source root.
	Subpath string
	// Description holds the trimmed contents of metadata/description when present.
	Description string
	// Dependencies lists declared dependency layer names from metadata/dependencies.
	Dependencies []string
	// BuildrootFragments holds sorted Buildroot fragment files under buildroot/.
	BuildrootFragments []FragmentFile
	// KernelFragments holds sorted Linux kernel fragment files under kernel/.
	KernelFragments []FragmentFile
	// BusyboxFragments holds sorted BusyBox fragment files under busybox/.
	BusyboxFragments []FragmentFile
	// UbootFragments holds sorted U-Boot fragment files under uboot/.
	UbootFragments []FragmentFile
	// Cflags holds non-comment target optimization flag snippets from cflags/.
	Cflags []string
	// BuildrootExtDir holds the path to buildroot_ext/ when present.
	BuildrootExtDir string
	// HasBuildrootExt reports whether this layer provides a buildroot_ext/ tree.
	HasBuildrootExt bool
	// BuildrootPatchesDir holds the path to buildroot_patches/ when present.
	BuildrootPatchesDir string
	// KernelPatchesDir holds the path to kernel_patches/ when present.
	KernelPatchesDir string
	// UbootPatchesDir holds the path to uboot_patches/ when present.
	UbootPatchesDir string
	// RootOverlayDir holds the path to root_overlay/ when present.
	RootOverlayDir string
	// HasRootOverlay reports whether this layer provides a root_overlay/ directory.
	HasRootOverlay bool
}
