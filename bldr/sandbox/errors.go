package bldr_sandbox

import "github.com/pkg/errors"

var (
	// ErrInvalidBundle is returned when a sandbox output bundle is missing or malformed.
	ErrInvalidBundle = errors.New("bldr sandbox: invalid build bundle")
	// ErrDigestMismatch is returned when the recomputed manifest digest differs from the bundle.
	ErrDigestMismatch = errors.New("bldr sandbox: manifest digest mismatch")
	// ErrPlatformMismatch is returned when the bundle platform ID differs from the requested platform.
	ErrPlatformMismatch = errors.New("bldr sandbox: platform id mismatch")
	// ErrBuildTypeMismatch is returned when the bundle build type differs from the requested build type.
	ErrBuildTypeMismatch = errors.New("bldr sandbox: build type mismatch")
	// ErrManifestIDMismatch is returned when the bundle manifest ID differs from the requested manifest.
	ErrManifestIDMismatch = errors.New("bldr sandbox: manifest id mismatch")
	// ErrUnsafePath is returned when an output entry path attempts traversal or is invalid.
	ErrUnsafePath = errors.New("bldr sandbox: unsafe output path")
	// ErrSymlinkNotAllowed is returned when the sandbox output contains a symlink or special file.
	ErrSymlinkNotAllowed = errors.New("bldr sandbox: symlinks and special files are not allowed in output")
	// ErrLimitExceeded is returned when the sandbox output exceeds configured byte, file, or depth limits.
	ErrLimitExceeded = errors.New("bldr sandbox: output limit exceeded")
	// ErrMissingEntrypoint is returned when the declared manifest entrypoint is absent from dist.
	ErrMissingEntrypoint = errors.New("bldr sandbox: declared entrypoint missing from dist")
	// ErrUnexpectedOutput is returned when /out contains entries outside the bundle contract.
	ErrUnexpectedOutput = errors.New("bldr sandbox: unexpected entry in output directory")
)
