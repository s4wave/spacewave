package provider_controller

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	provider "github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// stubProvider is a minimal provider.Provider whose Execute returns an error
// when failOnce is true.
type stubProvider struct {
	provider.Provider
	// err is returned by Execute.
	err error
}

// Execute returns the configured error.
func (p *stubProvider) Execute(context.Context) error { return p.err }

// TestProviderControllerClearsProviderOnExecuteExit verifies that when
// prov.Execute returns an error, ProviderController clears providerCtr so
// callers do not receive the dead provider instance while restarting.
func TestProviderControllerClearsProviderOnExecuteExit(t *testing.T) {
	// Build a ProviderController whose first provider Execute fails immediately.
	var calls atomic.Int32
	ctor := func(_ context.Context, _ *logrus.Entry, _ *provider.ProviderInfo, _ peer.Peer, _ provider.ProviderHandler) (provider.Provider, error) {
		if calls.Add(1) == 1 {
			return &stubProvider{err: errors.New("provider failed")}, nil
		}
		return &stubProvider{err: nil}, nil
	}
	ctrl := NewProviderControllerWithoutPeer(
		logrus.NewEntry(logrus.New()),
		nil,
		controller.NewInfo("provider/test", controller.MustParseVersion("0.1.0"), "test"),
		&provider.ProviderInfo{ProviderId: "test-provider"},
		ctor,
	)

	// Run Execute once and expect its failure.
	if err := ctrl.Execute(t.Context()); err == nil {
		t.Fatal("expected first Execute to return provider error")
	}

	// Verify providerCtr was cleared so GetProvider does not hand back the dead provider.
	waitCtx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if got, err := ctrl.GetProvider(waitCtx); err == nil {
		t.Fatalf("GetProvider returned stale dead provider %v after Execute exited", got)
	}
}
