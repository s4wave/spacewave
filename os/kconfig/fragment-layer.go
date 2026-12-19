package os_kconfig

// FragmentLayer holds the ordered fragment files contributed by one SkiffOS
// merge stage or config package.
type FragmentLayer struct {
	// Name identifies the layer or merge stage (for example, "virt/qemu").
	Name string
	// Origin classifies the layer's SkiffOS merge stage.
	Origin ValueOrigin
	// Dir holds the host directory path when read from disk, or empty for in-memory fixtures.
	Dir string
	// Files holds the domain fragment files in deterministic SkiffOS sorted order.
	Files []FragmentFile
}
