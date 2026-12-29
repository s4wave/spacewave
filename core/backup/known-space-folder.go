package core_backup

import s4wave_space "github.com/s4wave/spacewave/sdk/space"

// KnownSpaceFolder describes a local folder already backed by another Space
// (for example, a mounted checkout or linked folder known to the daemon).
type KnownSpaceFolder struct {
	// Path is the home-relative or absolute path to the Space-backed folder.
	Path string
	// Ref identifies the owning Space and target World object.
	Ref *s4wave_space.CrossSpaceRef
	// Reason optionally explains how the folder was matched to the Space.
	Reason string
}
