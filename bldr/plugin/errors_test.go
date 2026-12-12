package bldr_plugin

import (
	"context"
	stderrors "errors"
	"slices"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bifrost_rpc_errcode "github.com/s4wave/spacewave/net/rpc/errcode"
)

// pluginErrorTestCase pairs a registered plugin sentinel with its wire code.
type pluginErrorTestCase struct {
	// name identifies the sentinel in subtests.
	name string
	// sentinel is the registered error value.
	sentinel error
	// code is the wire error code registered for sentinel.
	code bifrost_rpc_errcode.ErrorCode
}

// registeredPluginErrors lists every plugin sentinel registered with starpc.
var registeredPluginErrors = []pluginErrorTestCase{
	{
		name:     "ErrEmptyPluginID",
		sentinel: ErrEmptyPluginID,
		code:     bifrost_rpc_errcode.ErrorCode_ERROR_CODE_PLUGIN_EMPTY_ID,
	},
	{
		name:     "ErrWorkerGone",
		sentinel: ErrWorkerGone,
		code:     bifrost_rpc_errcode.ErrorCode_ERROR_CODE_PLUGIN_WORKER_GONE,
	},
	{
		name:     "ErrNotHostPlugin",
		sentinel: ErrNotHostPlugin,
		code:     bifrost_rpc_errcode.ErrorCode_ERROR_CODE_PLUGIN_NOT_HOST_PLUGIN,
	},
	{
		name:     "ErrRelayRefused",
		sentinel: ErrRelayRefused,
		code:     bifrost_rpc_errcode.ErrorCode_ERROR_CODE_PLUGIN_RELAY_REFUSED,
	},
}

// stubActivationServer answers Check with a fixed error so tests can exercise
// real SRPC error encoding and decoding across the plugin RPC boundary.
type stubActivationServer struct {
	// err is returned by Check.
	err error
}

// Check returns the configured error.
func (s *stubActivationServer) Check(context.Context, *CheckActivationRequest) (*CheckActivationResponse, error) {
	return nil, s.err
}

// Activate returns the configured error.
func (s *stubActivationServer) Activate(context.Context, *ActivatePluginRequest) (*ActivatePluginResponse, error) {
	return nil, s.err
}

// TestPluginErrorCodesRoundTrip verifies that every registered plugin sentinel
// preserves its errors.Is identity across srpc.ErrorCodesOf and
// srpc.NewRemoteError, both bare and wrapped with custom text.
func TestPluginErrorCodesRoundTrip(t *testing.T) {
	for _, tc := range registeredPluginErrors {
		t.Run(tc.name, func(t *testing.T) {
			// Verify the bare sentinel encodes to its registered code and rebuilds with identity.
			wantCodes := []srpc.ErrorCode{srpc.ErrorCode(tc.code)}
			bareCodes := srpc.ErrorCodesOf(tc.sentinel)
			if !slices.Equal(bareCodes, wantCodes) {
				t.Fatalf("ErrorCodesOf(%v) = %v, want %v", tc.sentinel, bareCodes, wantCodes)
			}
			bareRemote := srpc.NewRemoteError(tc.sentinel.Error(), bareCodes...)
			if !stderrors.Is(bareRemote, tc.sentinel) {
				t.Fatalf("errors.Is(NewRemoteError(%v), %v) = false, want true", bareRemote, tc.sentinel)
			}

			// Verify a wrapped sentinel with custom text preserves both identity and message.
			wrapped := errors.Wrap(tc.sentinel, "custom plugin context")
			wrappedCodes := srpc.ErrorCodesOf(wrapped)
			if !slices.Equal(wrappedCodes, wantCodes) {
				t.Fatalf("ErrorCodesOf(wrapped) = %v, want %v", wrappedCodes, wantCodes)
			}
			wrappedRemote := srpc.NewRemoteError(wrapped.Error(), wrappedCodes...)
			if !stderrors.Is(wrappedRemote, tc.sentinel) {
				t.Fatalf("errors.Is(wrapped remote, %v) = false, want true", tc.sentinel)
			}
			if wrappedRemote.Error() != wrapped.Error() {
				t.Fatalf("wrapped remote message = %q, want %q", wrappedRemote.Error(), wrapped.Error())
			}

			// Verify a plain text copy without the sentinel carries no code and does not match.
			plain := stderrors.New(tc.sentinel.Error())
			if plainCodes := srpc.ErrorCodesOf(plain); len(plainCodes) != 0 {
				t.Fatalf("ErrorCodesOf(plain text) = %v, want empty", plainCodes)
			}
			plainRemote := srpc.NewRemoteError(plain.Error())
			if stderrors.Is(plainRemote, tc.sentinel) {
				t.Fatalf("errors.Is(plain text remote, %v) = true, want false", tc.sentinel)
			}
		})
	}
}

// TestPluginErrorCodesAcrossSRPC verifies that every registered plugin sentinel
// preserves its errors.Is identity and wrapped diagnostic across a real plugin
// SRPC server/client pipe.
func TestPluginErrorCodesAcrossSRPC(t *testing.T) {
	for _, tc := range registeredPluginErrors {
		t.Run(tc.name, func(t *testing.T) {
			// Serve the wrapped sentinel over a real SRPC activation pipe.
			wrapped := errors.Wrap(tc.sentinel, "plugin boundary context")
			mux := srpc.NewMux()
			if err := SRPCRegisterActivation(mux, &stubActivationServer{err: wrapped}); err != nil {
				t.Fatalf("register activation server: %v", err)
			}
			client := NewSRPCActivationClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))

			// Call across the SRPC boundary and verify identity and message survival.
			_, err := client.Check(t.Context(), &CheckActivationRequest{})
			if !stderrors.Is(err, tc.sentinel) {
				t.Fatalf("Check error = %v, want errors.Is(_, %v)", err, tc.sentinel)
			}
			if err.Error() != wrapped.Error() {
				t.Fatalf("Check error message = %q, want %q", err.Error(), wrapped.Error())
			}
		})
	}
}

// _ is a type assertion.
var _ SRPCActivationServer = (*stubActivationServer)(nil)
