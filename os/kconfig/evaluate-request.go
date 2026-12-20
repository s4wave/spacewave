package os_kconfig

// EvaluateRequest supplies all pinned inputs needed to evaluate one Kconfig
// domain without reading undeclared global state.
type EvaluateRequest struct {
	// Domain selects Buildroot, Linux, BusyBox, or U-Boot Kconfig.
	Domain KconfigDomain
	// SourceRoot holds the read-only SkiffOS or Buildroot root directory path.
	SourceRoot string
	// ToolBuildrootDir is supplied only by the sandbox helper, never by the wire request.
	// A detached SkiffOS layer tree uses the same read-only Buildroot as the build.
	ToolBuildrootDir string
	// ScratchDir holds an isolated writable scratch directory for tool builds and outputs.
	ScratchDir string
	// WorkspaceName names the SKIFF_WORKSPACE override namespace.
	WorkspaceName string
	// Arch selects the target Linux architecture (for example, "x86_64" or "arm64").
	Arch string
	// LinuxSourceDir optionally points to a read-only extracted Linux kernel source tree.
	LinuxSourceDir string
	// LinuxTarballDir optionally points to a read-only Buildroot dl/linux tarball directory.
	LinuxTarballDir string
	// BuildrootHostDir optionally points to a trusted worker-local read-only
	// Buildroot host/ sysroot containing the pinned cross-toolchain and host-pahole
	// for final Linux board parity. When empty, Linux resolution runs in explicit
	// preview mode using the host compiler and never claims final board parity.
	BuildrootHostDir string
	// Layers holds the ordered SkiffOS fragment layers for this domain.
	Layers []*FragmentLayer
	// BuildrootLayers optionally holds the ordered Buildroot fragment layers so
	// standalone Linux evaluation can resolve Buildroot linux.mk fixups.
	BuildrootLayers []*FragmentLayer
	// BuildrootConfig optionally holds pre-resolved Buildroot .config bytes for
	// deriving Buildroot linux.mk kernel fixups and target toolchain metadata.
	BuildrootConfig []byte
	// BuildrootExternalDirs holds read-only BR2_EXTERNAL directory paths in merge order.
	BuildrootExternalDirs []string
	// BuildrootPatchesDirs holds read-only buildroot_patches directory paths in merge order.
	BuildrootPatchesDirs []string
	// KernelPatchesDirs holds read-only kernel_patches directory paths in merge order.
	KernelPatchesDirs []string
	// UbootPatchesDirs holds read-only uboot_patches directory paths in merge order.
	UbootPatchesDirs []string
	// RootOverlayDirs holds read-only root_overlay directory paths in merge order.
	RootOverlayDirs []string
	// TargetOptimization holds concatenated SkiffOS cflags/ strings for BR2_TARGET_OPTIMIZATION.
	TargetOptimization string
	// SkiffVersion holds the SkiffOS git describe version string (REPLACEME_SKIFF_VERSION).
	SkiffVersion string
	// SkiffVersionCommit holds the short SkiffOS git commit (REPLACEME_SKIFF_VERSION_COMMIT).
	SkiffVersionCommit string
	// DraftRevision binds the returned DomainResolution to the caller's draft revision.
	DraftRevision uint64
	// Edits holds explicit user Kconfig edits to apply on top of the baseline.
	Edits []*KconfigEdit
	// ExistingOverrideFragment holds previously saved workspace override fragment text.
	ExistingOverrideFragment string
	// FragmentTargetPath names the workspace-relative destination path for the minimal fragment.
	FragmentTargetPath string
	// SourcePin records the pinned source identity for catalog and resolution outputs.
	SourcePin *SourcePin
}
