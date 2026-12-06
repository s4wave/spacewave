// Package forge_lib_skiffos_showinfo parses Buildroot's "make show-info" JSON
// into a package dependency DAG for per-package Forge build Steps (Phase 9).
package forge_lib_skiffos_showinfo

// PackageNode describes one Buildroot package from make show-info.
type PackageNode struct {
	// Name is the Buildroot package name.
	Name string `json:"-"`
	// Type is "target" or "host".
	Type string `json:"type"`
	// Version is the package version string.
	Version string `json:"version"`
	// Dependencies lists packages that must build before this one.
	Dependencies []string `json:"dependencies"`
	// ReverseDependencies lists packages that depend on this one.
	ReverseDependencies []string `json:"reverse_dependencies"`
	// ReuseKey is the deterministic cache key covering config, version, and
	// predecessor ReuseKeys.
	ReuseKey string `json:"-"`
}
