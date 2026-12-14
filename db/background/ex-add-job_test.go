package background

import (
	"context"
	"testing"
	"time"

	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/sirupsen/logrus"
)

// TestExAddJobLoadsControllerAndReleases verifies ExAddJob returns before the
// job runs, loads the background controller from its factory, and stops the
// job when released.
func TestExAddJobLoadsControllerAndReleases(t *testing.T) {
	// Build a bus that knows the factory but runs no background controller.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, sr, err := cbc.NewCoreBus(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	sr.AddFactory(NewFactory(b))

	// Register a job that holds its run until it is canceled.
	started, stopped := make(chan struct{}), make(chan struct{})
	release, err := ExAddJob(ctx, b, "fill", func(ctx context.Context) error {
		// Report the start, then hold the run until it is canceled.
		close(started)
		<-ctx.Done()

		// Report the stop.
		close(stopped)
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}

	// The loaded controller runs the job.
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("the job did not start")
	}

	// Releasing the registration cancels the run.
	release()
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("the job did not stop after release")
	}
}
