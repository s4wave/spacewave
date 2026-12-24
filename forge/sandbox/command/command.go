// Package sandbox_command defines the supervised command contract of a sandbox.
// The guest serves CommandService, and the hosting Device relays it to clients
// in the Space.
package sandbox_command

import (
	"strings"

	"github.com/pkg/errors"
)

const (
	// MaxCommandIDBytes bounds StartCommandRequest.CommandId.
	MaxCommandIDBytes = 128
	// MaxArgvBytes bounds the total size of StartCommandRequest.Argv, so a list
	// of every kept command fits in one message.
	MaxArgvBytes = 64 << 10
	// MaxEnvBytes bounds the total size of StartCommandRequest.Env.
	MaxEnvBytes = 64 << 10
	// MaxStdinBytes bounds the input of one request, and the input a command has
	// accepted but not read yet.
	MaxStdinBytes = 256 << 10
)

// Validate checks that the request names a command within the size limits.
func (r *StartCommandRequest) Validate() error {
	// Require a bounded command ID and an executable.
	if err := validateCommandID(r.GetCommandId()); err != nil {
		return err
	}
	if len(r.GetArgv()) == 0 || strings.TrimSpace(r.GetArgv()[0]) == "" {
		return errors.New("sandbox command: argv is required")
	}

	// Bound the arguments, environment and initial input.
	var argvBytes, envBytes int
	for _, arg := range r.GetArgv() {
		argvBytes += len(arg)
	}
	for key, value := range r.GetEnv() {
		if key == "" || strings.ContainsAny(key, "=\x00") {
			return errors.Errorf("sandbox command: invalid environment variable name %q", key)
		}
		envBytes += len(key) + len(value)
	}
	if argvBytes > MaxArgvBytes {
		return errors.Errorf("sandbox command: argv has %d bytes, limit %d", argvBytes, MaxArgvBytes)
	}
	if envBytes > MaxEnvBytes {
		return errors.Errorf("sandbox command: env has %d bytes, limit %d", envBytes, MaxEnvBytes)
	}
	return validateStdin(r.GetStdin())
}

// Validate checks that the request names a command and bounds its input.
func (r *WriteCommandStdinRequest) Validate() error {
	if err := validateCommandID(r.GetCommandId()); err != nil {
		return err
	}
	return validateStdin(r.GetData())
}

// validateCommandID requires a non-empty bounded command ID.
func validateCommandID(id string) error {
	if id == "" {
		return errors.New("sandbox command: command_id is required")
	}
	if len(id) > MaxCommandIDBytes {
		return errors.Errorf("sandbox command: command_id has %d bytes, limit %d", len(id), MaxCommandIDBytes)
	}
	return nil
}

// validateStdin bounds the input of one request.
func validateStdin(data []byte) error {
	if len(data) > MaxStdinBytes {
		return errors.Errorf("sandbox command: input has %d bytes, limit %d", len(data), MaxStdinBytes)
	}
	return nil
}
