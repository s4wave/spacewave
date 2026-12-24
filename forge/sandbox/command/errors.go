package sandbox_command

import "github.com/pkg/errors"

var (
	// ErrCommandNotFound is returned for a command ID the sandbox run does not
	// know: it never started, ended too long ago, or belonged to an earlier run.
	ErrCommandNotFound = errors.New("sandbox command: not found")
	// ErrCommandIDReused is returned when a start names a command ID that
	// already belongs to a different command.
	ErrCommandIDReused = errors.New("sandbox command: command_id belongs to a different command")
	// ErrTooManyCommands is returned when the sandbox runs its limit of commands.
	ErrTooManyCommands = errors.New("sandbox command: too many running commands")
	// ErrStdinClosed is returned for new input after the command's input ended.
	ErrStdinClosed = errors.New("sandbox command: standard input is closed")
	// ErrStdinGap is returned when an input offset is past the accepted input.
	ErrStdinGap = errors.New("sandbox command: input offset is past the accepted input")
	// ErrOutputOffset is returned when an output offset is past the output.
	ErrOutputOffset = errors.New("sandbox command: output offset is past the output")
	// ErrStopping is returned for a start while the sandbox is stopping.
	ErrStopping = errors.New("sandbox command: sandbox is stopping")
	// ErrUnsupportedPlatform is returned for a start outside Linux.
	ErrUnsupportedPlatform = errors.New("sandbox command: commands run only on Linux")
)
