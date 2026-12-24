// Package os_space holds the checks that every Space-scoped OS service makes
// before it uses an object a caller named: the caller's authority, the object
// key, the build Device and the immutable source pin. The build, sources and
// authoring services share this one copy so that a fix to a check reaches all
// of them.
package os_space

import (
	"github.com/pkg/errors"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// Two readers match phrases in these messages, because an error reaches them as
// text: app/os/source-ref.ts explains a refusal, and classifyFailurePhase in
// os/build tells a denied run from a failed one by "access denied".
var (
	// ErrAccessDenied is returned when the caller is not bound to this Space or
	// the local DevicePolicy refuses Bubblewrap execution.
	ErrAccessDenied = errors.New("os: access denied: caller is not authorized for this Space")
	// ErrHostPathDenied is returned when an object key is malformed or uses host
	// filesystem path syntax.
	ErrHostPathDenied = os_workspace.ErrHostPathDenied
	// ErrUnpinnedSource is returned when a source reference lacks an immutable pin.
	ErrUnpinnedSource = os_workspace.ErrUnpinnedSource
	// ErrSourcePinMismatch is returned when a pin is malformed or names content
	// the Space World object does not hold.
	ErrSourcePinMismatch = errors.New("os: source revision pin does not match Space World object")
	// ErrDeviceNotApproved is returned when the requested Device is missing,
	// revoked, not selectable, blocked by policy, or lacks approved bwrap support.
	ErrDeviceNotApproved = errors.New("os: build device is unknown or not approved")
)
