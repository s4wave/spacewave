package s4wave_quickstart_registry

import (
	"fmt"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// TestResponseErrorCode proves the registry carries a class only to a client
// that decodes it, and never carries an unknown durability outcome.
func TestResponseErrorCode(t *testing.T) {
	// Describe each error against the client that receives it.
	timeout := errors.Wrap(&world.PluginOpTimeoutError{}, "seed")
	unspecified := s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED
	cases := []struct {
		name  string
		known s4wave_world.WorldErrorCode
		err   error
		want  s4wave_world.WorldErrorCode
	}{
		{"timeout", s4wave_world.KnownErrorCode, timeout, s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_OP_TIMEOUT},
		{"unavailable", s4wave_world.KnownErrorCode, &world.PluginUnavailableError{Err: errors.New("x")}, s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_UNAVAILABLE},
		{"refusal", s4wave_world.KnownErrorCode, world.ErrUnhandledOp, s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNHANDLED_OP},
		{"client decodes no code", unspecified, timeout, unspecified},
		{"client decodes fewer codes", s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_OBJECT_NOT_FOUND, timeout, unspecified},
		{"plain error", s4wave_world.KnownErrorCode, errors.New("plain"), unspecified},
		{"unknown outcome", s4wave_world.KnownErrorCode, fmt.Errorf("%w: %w", world.ErrDurabilityUnknown, &world.PluginOpTimeoutError{}), unspecified},
	}

	// Check the code carried for each case.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Classify the error for a client that decodes up to known.
			if got := ResponseErrorCode(tc.known, tc.err); got != tc.want {
				t.Fatalf("ResponseErrorCode = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestResponseGetError proves a response restores its typed error, and that an
// older response carrying no code reads as a seed that ran.
func TestResponseGetError(t *testing.T) {
	// Verify a response with no code, as an older plugin sends, restores no error.
	if err := (&SeedQuickstartResponse{IndexPath: "a"}).GetError(); err != nil {
		t.Fatalf("response without a code returned %v", err)
	}
	if err := (&ExecuteQuickstartResponse{IndexPath: "a"}).GetError(); err != nil {
		t.Fatalf("response without a code returned %v", err)
	}

	// Verify a code restores its typed error and keeps the server's message.
	err := (&ExecuteQuickstartResponse{
		ErrorCode:    s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_OP_TIMEOUT,
		ErrorMessage: "seed took too long",
	}).GetError()
	var timeout *world.PluginOpTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("GetError = %v, want a PluginOpTimeoutError", err)
	}
	if err.Error() != "seed took too long" {
		t.Fatalf("GetError message = %q", err.Error())
	}

	// Verify a code this build does not know never reads as a seed that ran.
	err = (&SeedQuickstartResponse{ErrorCode: s4wave_world.KnownErrorCode + 50}).GetError()
	var unknown *s4wave_world.UnknownErrorCodeError
	if !errors.As(err, &unknown) {
		t.Fatalf("GetError = %v, want an UnknownErrorCodeError", err)
	}
}
