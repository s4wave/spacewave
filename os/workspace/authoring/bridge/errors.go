// Package os_workspace_authoring_bridge exposes WorkspaceAuthoringService over
// Spacewave's authorized Space-scoped transport using verified pinned Space
// World Repo/UnixFS sources and Forge Sandbox isolation. It refuses
// request-provided host paths, unpinned sources, unauthorized callers,
// read-only writes, and unsandboxed host make.
package os_workspace_authoring_bridge

import (
	"github.com/pkg/errors"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

var (
	// ErrCatalogTooLarge reports that a catalog exceeds StarPC's unary packet
	// limit and must be fetched through StreamCatalog.
	ErrCatalogTooLarge = os_workspace.ErrCatalogTooLarge
	// ErrHostPathDenied reports that a request supplied a host filesystem path
	// instead of a Space World Repo or UnixFS object key.
	ErrHostPathDenied = errors.New("authoring bridge: host filesystem paths are forbidden; use a Space World Repo or UnixFS key")
	// ErrUnpinnedSource reports that a source reference omitted an immutable
	// commit SHA or UnixFS root ref pin.
	ErrUnpinnedSource = errors.New("authoring bridge: source reference must include an immutable revision pin")
	// ErrSourcePinMismatch reports that the Space World object does not match
	// the requested commit SHA or UnixFS root ref pin.
	ErrSourcePinMismatch = errors.New("authoring bridge: source revision pin does not match Space World object")
	// ErrSourceNotFound reports that the referenced source object does not exist
	// in this Space's World.
	ErrSourceNotFound = errors.New("authoring bridge: source object not found in Space World")
	// ErrUnsupportedSourceType reports that the Space World object is neither a
	// Git Repo, Git Worktree, nor UnixFS directory.
	ErrUnsupportedSourceType = errors.New("authoring bridge: source object must be a Git Repo, Git Worktree, or UnixFS directory")
	// ErrAccessDenied reports that the RPC caller is not authorized for this Space.
	ErrAccessDenied = errors.New("authoring bridge: caller is not authorized for this Space")
	// ErrWriteDenied reports that the caller holds read-only Space access and
	// cannot mutate authoring sources or save drafts.
	ErrWriteDenied = errors.New("authoring bridge: write authority is required to modify sources or save drafts")
	// ErrSymlinkEscape reports that a checked-out source tree contained a symlink
	// escaping its staging root.
	ErrSymlinkEscape = errors.New("authoring bridge: source tree contains escaping symlink")
)
