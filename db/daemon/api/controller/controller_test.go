package hydra_api_controller

import (
	"context"
	"testing"

	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/sirupsen/logrus"
)

// TestCloseBesideExecute checks that closing the controller while it starts
// neither races with Execute nor makes it panic.
func TestCloseBesideExecute(t *testing.T) {
	// Start a bus for the API.
	le := logrus.NewEntry(logrus.New())
	b, _, err := controllerbus_core.NewCoreBus(t.Context(), le)
	if err != nil {
		t.Fatal(err)
	}

	// Close the controller beside its start, then end it.
	for range 20 {
		ctx, cancel := context.WithCancel(t.Context())
		ctrl := NewController(le, "127.0.0.1:0", b, &Config{})
		done := make(chan error, 1)
		go func() { done <- ctrl.Execute(ctx) }()
		if err := ctrl.Close(); err != nil {
			t.Fatal(err)
		}
		cancel()
		if err := <-done; err != nil && ctx.Err() == nil {
			t.Fatal(err)
		}
	}
}
