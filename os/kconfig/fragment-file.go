package os_kconfig

// FragmentFile holds one sorted Kconfig fragment file inside a SkiffOS layer.
type FragmentFile struct {
	// RelPath is the layer-relative slash path (for example, "kernel/qemu").
	RelPath string
	// Content holds the UTF-8 fragment contents.
	Content string
}
