//go:build !js

package git_cli

import (
	"fmt"

	"github.com/pkg/errors"
)

const (
	// exitFailure is the exit code of a command that Git refuses.
	exitFailure = 1
	// exitFatal is the exit code of a command that could not run.
	exitFatal = 128
)

// exitError ends the command with an exit code.
type exitError struct {
	// code is the exit code.
	code int
	// message is printed to standard error unless it is empty.
	message string
}

// Error returns the message.
func (e *exitError) Error() string {
	return e.message
}

// fatalf returns the error of a command that could not run.
func fatalf(format string, args ...any) error {
	return &exitError{code: exitFatal, message: "fatal: " + fmt.Sprintf(format, args...)}
}

// refusef returns the error of a command that Git refuses.
func refusef(format string, args ...any) error {
	return &exitError{code: exitFailure, message: "error: " + fmt.Sprintf(format, args...)}
}

// unsupportedError names an argument that this command does not implement. A
// command that only reads then runs in the real Git instead.
type unsupportedError string

// Error describes the argument.
func (e unsupportedError) Error() string {
	return fmt.Sprintf("%s is not supported in a Spacewave checkout", string(e))
}

// isUnsupported reports whether err is an unsupportedError.
func isUnsupported(err error) bool {
	var unsupported unsupportedError
	return errors.As(err, &unsupported)
}

// _ is a type assertion.
var _ error = (*exitError)(nil)
