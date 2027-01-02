package os_kconfig

import "github.com/pkg/errors"

var (
	// ErrInvalidDomain is returned when an unknown or unsupported Kconfig domain is requested.
	ErrInvalidDomain = errors.New("kconfig: invalid domain")
	// ErrMissingSource is returned when a required read-only SkiffOS, Buildroot, or Linux tree is absent.
	ErrMissingSource = errors.New("kconfig: missing source tree")
	// ErrUnknownSymbol is returned when an edit references a symbol absent from the pinned catalog.
	ErrUnknownSymbol = errors.New("kconfig: unknown symbol")
	// ErrDependencyCycle is returned when SkiffOS layer dependencies contain a cycle.
	ErrDependencyCycle = errors.New("kconfig: layer dependency cycle")
	// ErrRoundtripMismatch is returned when clean regeneration from the minimal fragment diverges.
	ErrRoundtripMismatch = errors.New("kconfig: round-trip digest mismatch")
	// ErrReadOnlySourceModified is returned when a source tree changed during evaluation.
	ErrReadOnlySourceModified = errors.New("kconfig: read-only source modified")
	// ErrInvalidEdit is returned when an edit cannot be written as one assignment.
	ErrInvalidEdit = errors.New("kconfig: invalid edit")
	// ErrNativeToolUnavailable is returned when native Kconfig build tools are unavailable.
	ErrNativeToolUnavailable = errors.New("kconfig: native kconfig tool unavailable")
)
