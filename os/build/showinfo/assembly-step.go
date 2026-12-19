package os_build_showinfo

// AssemblyStep describes one post-package finalization, rootfs, image, or hook step.
type AssemblyStep struct {
	// Name is the unique step name within the assembly pipeline.
	Name string
	// Kind classifies the step such as finalize, rootfs, image, or hook.
	Kind string
	// Inputs lists the package or prior step names consumed by this step.
	Inputs []string
	// Required reports whether this assembly step must run for a valid build.
	Required bool
}
