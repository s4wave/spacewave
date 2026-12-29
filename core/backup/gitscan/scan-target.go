package backup_gitscan

import s4wave_space "github.com/s4wave/spacewave/sdk/space"

// ScanTarget identifies one Git checkout or worktree to inspect.
type ScanTarget struct {
	// RelPath is the slash-normalized path relative to the home directory.
	RelPath string
	// AbsPath is the absolute path to the checkout on disk.
	AbsPath string
	// IsSubmodule is true when discovered from a superproject .gitmodules path.
	IsSubmodule bool
	// ParentPath is the home-relative path of the superproject when IsSubmodule is true.
	ParentPath string
	// KnownSpaceRef optionally supplies a CrossSpaceRef already known from classification.
	KnownSpaceRef *s4wave_space.CrossSpaceRef
}
