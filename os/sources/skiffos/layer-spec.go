// Package os_sources_skiffos implements SkiffOS layered composition (board
// layer, ordered SKIFF_CONFIG packages, overlays, and workspace overrides with
// per-symbol provenance and shadowing traces) above Buildroot.
package os_sources_skiffos

import os_sources "github.com/s4wave/spacewave/os/sources"

// LayerSpec defines one ordered SkiffOS configuration package or workspace
// override layer applied bottom-to-top before invoking Buildroot.
type LayerSpec struct {
	// Name identifies this SkiffOS layer (for example, "intel/x64", "virt/qemu",
	// "spacewave/os", or "workspace/override").
	Name string
	// Revision pins the git commit SHA or Space tree digest of this layer.
	Revision string
	// SourceURI is the canonical repository URL or Space object key.
	SourceURI string
	// IsBoardLayer reports whether this layer supplies the board adapter.
	IsBoardLayer bool
	// BootProtocol declares the board boot protocol when IsBoardLayer is true.
	BootProtocol os_sources.BootProtocol
	// BuildrootFragments maps layer-relative buildroot config file paths to raw
	// BR2_* fragment contents.
	BuildrootFragments map[string][]byte
	// KernelFragments maps layer-relative kernel config file paths to raw
	// CONFIG_* fragment contents.
	KernelFragments map[string][]byte
	// OverlayFiles maps root-relative overlay paths to file bytes.
	OverlayFiles map[string][]byte
}
