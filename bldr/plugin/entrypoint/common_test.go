package plugin_entrypoint

import (
	"context"
	"errors"
	"testing"

	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/sirupsen/logrus"
)

func TestHandlePluginEntrypointError(t *testing.T) {
	tests := []struct {
		name          string
		err           error
		wantForwarded bool
	}{
		{
			name: "normal generation close ignored",
			err: errors.New(
				"RuntimeClientClosedError: WebRuntimeClient: plugin/spacewave-core: runtime client generation 1 closed: normal-close",
			),
			wantForwarded: false,
		},
		{
			name: "runtime error forwarded",
			err: errors.New(
				"RuntimeClientClosedError: WebRuntimeClient: plugin/spacewave-core: runtime client generation 1 closed: runtime-error",
			),
			wantForwarded: true,
		},
		{
			name: "malformed generation forwarded",
			err: errors.New(
				"RuntimeClientClosedError: WebRuntimeClient: plugin/spacewave-core: runtime client generation first closed: normal-close",
			),
			wantForwarded: true,
		},
		{
			name:          "instance close forwarded",
			err:           errors.New("WebRuntimeClientInstance closed: plugin/spacewave-core"),
			wantForwarded: true,
		},
		{
			name:          "fatal error forwarded",
			err:           errors.New("fatal controller error"),
			wantForwarded: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errCh := make(chan error, 1)
			handlePluginEntrypointError(errCh, test.err)

			select {
			case got := <-errCh:
				if !test.wantForwarded {
					t.Fatalf("normal lifecycle error was forwarded: %v", got)
				}
				if got != test.err {
					t.Fatalf("forwarded error %v, want %v", got, test.err)
				}
			default:
				if test.wantForwarded {
					t.Fatal("fatal error was not forwarded")
				}
			}
		})
	}
}

func TestIsExpectedPluginEntrypointError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "context canceled",
			err:  context.Canceled,
			want: true,
		},
		{
			name: "normal generation close",
			err: errors.New(
				"RuntimeClientClosedError: WebRuntimeClient: plugin/spacewave-core: runtime client generation 1 closed: normal-close",
			),
			want: true,
		},
		{
			name: "runtime error",
			err: errors.New(
				"RuntimeClientClosedError: WebRuntimeClient: plugin/spacewave-core: runtime client generation 1 closed: runtime-error",
			),
			want: false,
		},
		{
			name: "malformed generation",
			err: errors.New(
				"RuntimeClientClosedError: WebRuntimeClient: plugin/spacewave-core: runtime client generation first closed: normal-close",
			),
			want: false,
		},
		{
			name: "instance close",
			err:  errors.New("WebRuntimeClientInstance closed: plugin/spacewave-core"),
			want: false,
		},
		{
			name: "fatal error",
			err:  errors.New("fatal controller error"),
			want: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isExpectedPluginEntrypointError(test.err); got != test.want {
				t.Fatalf(
					"isExpectedPluginEntrypointError() = %v, want %v",
					got,
					test.want,
				)
			}
		})
	}
}

func TestStartInitialCapabilityRegistration(t *testing.T) {
	// Set up the readiness and completion channels.
	ctx := t.Context()
	handlerReady := make(chan func(), 1)
	completeCalled := make(chan struct{}, 1)
	resultCh := make(chan error, 1)
	errCh := make(chan error, 1)

	// Run the registration in the background.
	go func() {
		resultCh <- startInitialCapabilityRegistration(
			ctx,
			nil,
			func(ctx context.Context, _ *srpc.Server, ready func()) error {
				handlerReady <- ready
				<-ctx.Done()
				return ctx.Err()
			},
			errCh,
			func(context.Context) error {
				completeCalled <- struct{}{}
				return nil
			},
		)
	}()

	// Completion must wait for the handler to report readiness.
	ready := <-handlerReady
	select {
	case <-completeCalled:
		t.Fatal("initial capability registration completed before the stream handler was ready")
	default:
	}

	// Signal readiness and check the registration completes.
	ready()
	if err := <-resultCh; err != nil {
		t.Fatal(err)
	}
	select {
	case <-completeCalled:
	default:
		t.Fatal("initial capability registration did not complete after the stream handler was ready")
	}
}

func TestStartInitialCapabilityRegistrationHandlerFailure(t *testing.T) {
	// A failing stream handler must surface its error without completing.
	wantErr := errors.New("stream handler failed")
	completeCalled := false

	// Run the registration with the failing handler.
	err := startInitialCapabilityRegistration(
		context.Background(),
		nil,
		func(context.Context, *srpc.Server, func()) error {
			return wantErr
		},
		make(chan error, 1),
		func(context.Context) error {
			completeCalled = true
			return nil
		},
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("startInitialCapabilityRegistration() error = %v, want %v", err, wantErr)
	}
	if completeCalled {
		t.Fatal("initial capability registration completed after the stream handler failed")
	}
}

func TestStartInitialCapabilityRegistrationCancellation(t *testing.T) {
	// Cancel the registration after the stream handler starts.
	ctx, cancel := context.WithCancel(context.Background())
	handlerStarted := make(chan struct{})
	resultCh := make(chan error, 1)
	completeCalled := false

	// Run the registration in the background.
	go func() {
		err := startInitialCapabilityRegistration(
			ctx,
			nil,
			func(ctx context.Context, _ *srpc.Server, _ func()) error {
				close(handlerStarted)
				<-ctx.Done()
				return ctx.Err()
			},
			make(chan error, 1),
			func(context.Context) error {
				completeCalled = true
				return nil
			},
		)
		resultCh <- err
	}()

	// The canceled registration must report the context error.
	<-handlerStarted
	cancel()
	if err := <-resultCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("startInitialCapabilityRegistration() error = %v, want %v", err, context.Canceled)
	}
	if completeCalled {
		t.Fatal("initial capability registration completed after cancellation")
	}
}

// TestPluginActivationProbe checks that a Go plugin answers the scheduler's
// replacement probe with prepared activation (P1) by default without blocking.
func TestPluginActivationProbe(t *testing.T) {
	// Build a bus and the plugin RPC mux over an in-memory pipe.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	b, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(NewPluginRpcMux(le, b))))

	// The activation probe must report prepared activation by default.
	act := bldr_plugin.NewSRPCActivationClient(client)
	if _, err := act.Check(ctx, &bldr_plugin.CheckActivationRequest{}); err != nil {
		t.Fatalf("probe did not report prepared activation: %v", err)
	}
	if _, err := act.Activate(ctx, &bldr_plugin.ActivatePluginRequest{}); err != nil {
		t.Fatalf("activate failed: %v", err)
	}
}
