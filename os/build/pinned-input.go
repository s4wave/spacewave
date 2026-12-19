package os_build

import (
	"path"

	"github.com/s4wave/spacewave/db/block"
)

// PinnedInput identifies one immutable UnixFS tree input bound into a child
// Space and mounted read-only inside build sandboxes.
type PinnedInput struct {
	// Name is the input identifier used in Forge Task inputs and mount paths.
	Name string
	// SourceKey is the parent Space World object key supplying this input.
	SourceKey string
	// RootRef optionally pins the exact UnixFS root BlockRef in the parent Space.
	RootRef *block.BlockRef
	// Digest is the optional verified content digest recorded at plan time.
	Digest string
	// SandboxTarget optionally overrides the read-only mount path inside sandboxes.
	// Defaults to /tmp/in/<Name>.
	SandboxTarget string
}

// EffectiveTarget returns the validated read-only sandbox mount path for p.
func (p PinnedInput) EffectiveTarget() string {
	if p.SandboxTarget != "" {
		return path.Clean(p.SandboxTarget)
	}
	return "/tmp/in/" + p.Name
}
