package backup_macos

import "github.com/pkg/errors"

var (
	// ErrNilRunner is returned when a constructor receives a nil CommandRunner.
	ErrNilRunner = errors.New("backup/macos: command runner cannot be nil")
	// ErrEmptyHomeDir is returned when an operation requires a home directory path.
	ErrEmptyHomeDir = errors.New("backup/macos: home directory cannot be empty")
	// ErrEmptyDomain is returned when a preference domain name is empty.
	ErrEmptyDomain = errors.New("backup/macos: preference domain cannot be empty")
	// ErrInvalidDomain is returned when a preference domain name contains unsafe characters.
	ErrInvalidDomain = errors.New("backup/macos: invalid preference domain name")
	// ErrSymlinkTarget is returned when a destination path is a symbolic link.
	ErrSymlinkTarget = errors.New("backup/macos: refusing to write through symbolic link")
	// ErrInvalidPlistXML is returned when plist data cannot be validated as XML.
	ErrInvalidPlistXML = errors.New("backup/macos: invalid xml plist")
	// ErrInvalidBrewfile is returned when a Brewfile fails dry-run syntax validation.
	ErrInvalidBrewfile = errors.New("backup/macos: invalid Brewfile")
	// ErrInvalidAgentFilename is returned when a LaunchAgent filename is invalid.
	ErrInvalidAgentFilename = errors.New("backup/macos: invalid LaunchAgent filename")
	// ErrInvalidToolchainSpec is returned when a toolchain name, target, or version is unsafe.
	ErrInvalidToolchainSpec = errors.New("backup/macos: invalid toolchain identifier or version")
)
