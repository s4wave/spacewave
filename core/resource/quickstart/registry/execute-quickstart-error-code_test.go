package resource_quickstart_registry

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_quickstart_registry "github.com/s4wave/spacewave/sdk/quickstart/registry"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// errorCodeHandler is a seed handler that fails with a configured error.
type errorCodeHandler struct {
	// mtx guards knownCodes.
	mtx sync.Mutex
	// seed returns the handler's response, which may carry a code.
	seed func(req *s4wave_quickstart_registry.SeedQuickstartRequest) (*s4wave_quickstart_registry.SeedQuickstartResponse, error)
	// knownCodes are the known_error_code values the registry sent.
	knownCodes []s4wave_world.WorldErrorCode
}

// SeedQuickstart records the registry's known_error_code and runs seed.
func (h *errorCodeHandler) SeedQuickstart(
	_ context.Context,
	req *s4wave_quickstart_registry.SeedQuickstartRequest,
) (*s4wave_quickstart_registry.SeedQuickstartResponse, error) {
	// Record the known_error_code the registry sent.
	h.mtx.Lock()
	h.knownCodes = append(h.knownCodes, req.GetKnownErrorCode())
	h.mtx.Unlock()

	// Answer with the configured seed result.
	return h.seed(req)
}

// failWith returns a seed function that fails with err the way a plugin
// handler does: through SeedErrorResponse, so only a class the registry
// decodes becomes a response code.
func failWith(err error) func(*s4wave_quickstart_registry.SeedQuickstartRequest) (*s4wave_quickstart_registry.SeedQuickstartResponse, error) {
	return func(req *s4wave_quickstart_registry.SeedQuickstartRequest) (*s4wave_quickstart_registry.SeedQuickstartResponse, error) {
		return s4wave_quickstart_registry.SeedErrorResponse(req, err)
	}
}

// executeWithHandler runs the registered Quickstart through the Go relay
// against handler, as a client whose request sets known.
func executeWithHandler(
	t *testing.T,
	handler *errorCodeHandler,
	known s4wave_world.WorldErrorCode,
) (*s4wave_quickstart_registry.ExecuteQuickstartResponse, error) {
	t.Helper()

	// Open a world testbed for the mounted Space engine.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Expose the seed handler through a plugin resource server.
	pluginRoot := srpc.NewMux()
	if err := s4wave_quickstart_registry.SRPCRegisterQuickstartHandlerService(pluginRoot, handler); err != nil {
		t.Fatal(err)
	}
	pluginResourceMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(pluginRoot, "").Register(pluginResourceMux); err != nil {
		t.Fatal(err)
	}
	pluginClient := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginResourceMux)))
	rel, err := tb.Bus.AddController(ctx, &testQuickstartPluginLoadController{client: pluginClient}, nil)
	if err != nil {
		t.Fatalf("AddController: %v", err)
	}
	defer rel()

	// Register the Quickstart and mount the Space the call seeds.
	registry := NewQuickstartRegistryResource(le, tb.Bus, nil)
	registry.registrations[1] = testRegistration()
	const spaceResourceID uint32 = 7
	spaceResource := resource_space.NewSpaceResourceWithSessionPeerID(le, tb.Bus, &testQuickstartSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
	}, tb.Volume.GetPeerID().String())
	resourceCtx := &testQuickstartResourceClientContext{
		ctx:    ctx,
		values: map[uint32]any{spaceResourceID: spaceResource},
	}

	// Execute the Quickstart as a client that decodes up to known.
	return registry.ExecuteQuickstart(
		resource_server.WithResourceClientContext(ctx, resourceCtx),
		&s4wave_quickstart_registry.ExecuteQuickstartRequest{
			QuickstartId:    "notes-blog",
			SpaceResourceId: spaceResourceID,
			KnownErrorCode:  known,
		},
	)
}

// testRegistration returns the Quickstart registration the error tests run.
func testRegistration() *s4wave_quickstart_registry.QuickstartRegistration {
	return &s4wave_quickstart_registry.QuickstartRegistration{
		QuickstartId:   "notes-blog",
		RegistrationId: 1,
		PluginId:       "test-plugin",
		Name:           "Blog",
		Description:    "Blog workspace",
		Category:       "documents",
	}
}

// TestExecuteQuickstartCarriesErrorClass proves a seed failure keeps its class
// from the plugin handler through the Go relay to the client, so a plugin
// timeout and a refusal read differently.
func TestExecuteQuickstartCarriesErrorClass(t *testing.T) {
	timeout := &world.PluginOpTimeoutError{PluginID: "test-plugin"}
	cases := []struct {
		name     string
		err      error
		wantCode s4wave_world.WorldErrorCode
		check    func(t *testing.T, err error)
	}{
		{
			name:     "timeout",
			err:      errors.Wrap(timeout, "seed notes"),
			wantCode: s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_OP_TIMEOUT,
			check: func(t *testing.T, err error) {
				var got *world.PluginOpTimeoutError
				if !errors.As(err, &got) {
					t.Fatalf("restored error is not a PluginOpTimeoutError: %v", err)
				}
				if errors.Is(err, world.ErrUnhandledOp) {
					t.Fatal("a timeout read as a refusal")
				}
			},
		},
		{
			name:     "refusal",
			err:      errors.Wrap(world.ErrUnhandledOp, "seed notes"),
			wantCode: s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNHANDLED_OP,
			check: func(t *testing.T, err error) {
				var got *world.PluginOpTimeoutError
				if errors.As(err, &got) {
					t.Fatal("a refusal read as a timeout")
				}
				if !errors.Is(err, world.ErrUnhandledOp) {
					t.Fatalf("restored error is not ErrUnhandledOp: %v", err)
				}
			},
		},
		{
			name:     "not found",
			err:      errors.Wrap(world.ErrObjectNotFound, "seed notes"),
			wantCode: s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_OBJECT_NOT_FOUND,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, world.ErrObjectNotFound) {
					t.Fatalf("restored error is not ErrObjectNotFound: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Run a seed handler that fails with the class.
			handler := &errorCodeHandler{seed: failWith(tc.err)}
			resp, err := executeWithHandler(t, handler, s4wave_world.KnownErrorCode)
			if err != nil {
				t.Fatalf("ExecuteQuickstart: %v", err)
			}

			// Verify the relay sent the plugin the codes this build decodes.
			if len(handler.knownCodes) != 1 || handler.knownCodes[0] != s4wave_world.KnownErrorCode {
				t.Fatalf("plugin known_error_code = %v, want %v", handler.knownCodes, s4wave_world.KnownErrorCode)
			}

			// Verify the response carries the class, the message and no routing hints.
			if got := resp.GetErrorCode(); got != tc.wantCode {
				t.Fatalf("ErrorCode = %v, want %v", got, tc.wantCode)
			}
			if !strings.Contains(resp.GetErrorMessage(), "seed notes") {
				t.Fatalf("ErrorMessage = %q lost the plugin's message", resp.GetErrorMessage())
			}
			if resp.GetIndexPath() != "" || len(resp.GetPluginIds()) != 0 {
				t.Fatalf("failed seed returned routing hints: %v", resp)
			}

			// Verify the Go client restores the typed error.
			restored := resp.GetError()
			if restored == nil {
				t.Fatal("GetError returned nil for a failed seed")
			}
			tc.check(t, restored)
		})
	}
}

// TestExecuteQuickstartOldClientFailsTheCall proves a client that sets no
// known_error_code gets a failed seed as an RPC error with its message, so it
// never reads a response carrying a code as a seed that ran.
func TestExecuteQuickstartOldClientFailsTheCall(t *testing.T) {
	// Run a plugin that returns a code, as one built for this registry does.
	handler := &errorCodeHandler{seed: func(*s4wave_quickstart_registry.SeedQuickstartRequest) (*s4wave_quickstart_registry.SeedQuickstartResponse, error) {
		return &s4wave_quickstart_registry.SeedQuickstartResponse{
			ErrorCode:    s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_OP_TIMEOUT,
			ErrorMessage: "seed notes timed out",
		}, nil
	}}
	resp, err := executeWithHandler(t, handler, s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED)

	// Verify the call fails with the message and no response.
	if err == nil {
		t.Fatalf("ExecuteQuickstart returned %v, want an error", resp)
	}
	if !strings.Contains(err.Error(), "seed notes timed out") {
		t.Fatalf("error = %q lost the plugin's message", err.Error())
	}
}

// TestExecuteQuickstartUnknownCodeFailsTheCall proves a code this build does
// not decode, from a newer plugin, fails the call instead of reading as success.
func TestExecuteQuickstartUnknownCodeFailsTheCall(t *testing.T) {
	// Run a plugin that returns a code newer than this build knows.
	handler := &errorCodeHandler{seed: func(*s4wave_quickstart_registry.SeedQuickstartRequest) (*s4wave_quickstart_registry.SeedQuickstartResponse, error) {
		return &s4wave_quickstart_registry.SeedQuickstartResponse{
			ErrorCode:    s4wave_world.KnownErrorCode + 50,
			ErrorMessage: "newer failure",
		}, nil
	}}
	resp, err := executeWithHandler(t, handler, s4wave_world.KnownErrorCode)

	// Verify the call fails with the message and no response.
	if err == nil {
		t.Fatalf("ExecuteQuickstart returned %v, want an error", resp)
	}
	if !strings.Contains(err.Error(), "newer failure") {
		t.Fatalf("error = %q lost the plugin's message", err.Error())
	}
}

// TestExecuteQuickstartPlainErrorKeepsMessage proves a plugin that returns a
// plain error, as one built before the field existed does, fails the call with
// its message and no class.
func TestExecuteQuickstartPlainErrorKeepsMessage(t *testing.T) {
	// Run a plugin that returns an error with no class.
	handler := &errorCodeHandler{seed: func(*s4wave_quickstart_registry.SeedQuickstartRequest) (*s4wave_quickstart_registry.SeedQuickstartResponse, error) {
		return nil, errors.New("plain seed failure")
	}}
	resp, err := executeWithHandler(t, handler, s4wave_world.KnownErrorCode)

	// Verify the call fails with the message.
	if err == nil {
		t.Fatalf("ExecuteQuickstart returned %v, want an error", resp)
	}
	if !strings.Contains(err.Error(), "plain seed failure") {
		t.Fatalf("error = %q lost the plugin's message", err.Error())
	}
}

// TestSeedErrorResponseNeverClassesUnknownDurability proves a write of unknown
// outcome carries no code, whatever class it wraps, so no client reads it as a
// refusal that wrote nothing.
func TestSeedErrorResponseNeverClassesUnknownDurability(t *testing.T) {
	// Wrap a timeout inside an unknown outcome.
	err := fmt.Errorf("seed: %w: %w", world.ErrDurabilityUnknown, &world.PluginOpTimeoutError{})

	// Verify the handler returns it as an error, not a response.
	resp, gotErr := s4wave_quickstart_registry.SeedErrorResponse(
		&s4wave_quickstart_registry.SeedQuickstartRequest{KnownErrorCode: s4wave_world.KnownErrorCode},
		err,
	)
	if gotErr == nil || resp != nil {
		t.Fatalf("SeedErrorResponse = %v, %v; want the error", resp, gotErr)
	}
}
