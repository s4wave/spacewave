package background

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
)

// ExAddJob registers a background job and keeps a background controller with
// the default config loaded while the job is registered.
//
// Unlike ExRunJob it waits for neither the controller nor the job, so a
// caller can register work at startup without delaying it. The returned
// function releases the job and the controller reference; the job stops when
// its last registrant releases it.
func ExAddJob(ctx context.Context, b bus.Bus, key string, run JobFunc) (func(), error) {
	// Keep the background controller loaded while the job is registered.
	_, ctrlRef, err := b.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&Config{}), nil)
	if err != nil {
		return nil, err
	}

	// Register the job under its key.
	jobRef, err := AddJob(ctx, b, key, run)
	if err != nil {
		ctrlRef.Release()
		return nil, err
	}
	return func() {
		jobRef.Release()
		ctrlRef.Release()
	}, nil
}
