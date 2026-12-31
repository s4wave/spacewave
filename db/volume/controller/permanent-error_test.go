package volume_controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// TestExecuteStopsOnPermanentError proves a permanent construction failure ends
// Execute without an error (so controllerbus does not restart the controller)
// and that GetVolume returns the failure instead of blocking forever.
func TestExecuteStopsOnPermanentError(t *testing.T) {
	// Build a controller whose volume constructor fails permanently.
	le := logrus.NewEntry(logrus.New())
	cause := errors.New("opfs GetRoot: SecurityError")
	wantErr := volume.Permanent(cause)

	// Construct the controller with the failing constructor.
	ctrl := NewController(le, &Config{}, nil, nil,
		func(ctx context.Context, le *logrus.Entry) (volume.Volume, error) {
			return nil, wantErr
		})

	// Assert Execute stops without an error on the permanent failure.
	if err := ctrl.Execute(context.Background()); err != nil {
		t.Fatalf("Execute returned %v, want nil so controllerbus does not retry", err)
	}

	// Assert GetVolume reports the permanent failure.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	vol, err := ctrl.GetVolume(ctx)
	if vol != nil {
		t.Fatalf("GetVolume returned a volume, want nil")
	}
	if !errors.Is(err, cause) {
		t.Fatalf("GetVolume returned %v, want it to wrap %v", err, cause)
	}
	if !volume.IsPermanent(err) {
		t.Fatalf("GetVolume error %v is not classified permanent", err)
	}
}

// TestExecuteRetriesTransientError proves a non-permanent construction failure
// still propagates out of Execute so controllerbus restarts with backoff.
func TestExecuteRetriesTransientError(t *testing.T) {
	// Build a controller whose volume constructor fails transiently.
	le := logrus.NewEntry(logrus.New())
	transient := errors.New("temporary failure")

	// Construct the controller with the failing constructor.
	ctrl := NewController(le, &Config{}, nil, nil,
		func(ctx context.Context, le *logrus.Entry) (volume.Volume, error) {
			return nil, transient
		})

	// Assert Execute propagates the transient error for retry.
	if err := ctrl.Execute(context.Background()); !errors.Is(err, transient) {
		t.Fatalf("Execute returned %v, want the transient error so it retries", err)
	}
	if got := ctrl.getTerminal(); got != nil {
		t.Fatalf("getTerminal returned %v, want nil for a transient error", got)
	}
}

// TestExecuteStopsAfterConsecutiveTransientFailures proves the consecutive
// construction-failure cap converts an endlessly retried transient failure
// (for example "opfs GetRoot: UnknownError") into a terminal error instead of
// looping forever under the loader's unbounded backoff.
func TestExecuteStopsAfterConsecutiveTransientFailures(t *testing.T) {
	// Build a controller whose volume constructor always fails transiently.
	le := logrus.NewEntry(logrus.New())
	transient := errors.New("opfs GetRoot: UnknownError")
	attempts := 0

	// Construct the controller with the failing constructor.
	ctrl := NewController(le, &Config{}, nil, nil,
		func(ctx context.Context, le *logrus.Entry) (volume.Volume, error) {
			attempts++
			return nil, transient
		})

	// Run transient failures up to the cap and assert each propagates.
	for i := range maxConstructionAttempts - 1 {
		if err := ctrl.Execute(context.Background()); !errors.Is(err, transient) {
			t.Fatalf("attempt %d: Execute returned %v, want the transient error so it retries", i+1, err)
		}
	}

	// Assert the final attempt converts to a terminal error.
	if err := ctrl.Execute(context.Background()); err != nil {
		t.Fatalf("Execute returned %v after %d attempts, want nil so controllerbus stops restarting", err, maxConstructionAttempts)
	}
	if attempts != maxConstructionAttempts {
		t.Fatalf("constructor ran %d times, want %d", attempts, maxConstructionAttempts)
	}

	// Assert GetVolume reports the terminal failure as permanent.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	vol, err := ctrl.GetVolume(ctx)
	if vol != nil {
		t.Fatalf("GetVolume returned a volume, want nil")
	}
	if !errors.Is(err, transient) {
		t.Fatalf("GetVolume returned %v, want it to wrap %v", err, transient)
	}
	if !volume.IsPermanent(err) {
		t.Fatalf("GetVolume error %v is not classified permanent", err)
	}
}

// TestCloseWakesVolumeWaiters proves that a controller whose construction
// failed does not leave its waiters behind when the bus closes it. The loader
// starts another controller, so a volume can never reach these waiters.
func TestCloseWakesVolumeWaiters(t *testing.T) {
	// Wait for the volume of a controller that cannot construct it.
	cause := errors.New("open state volume: not a volume")
	ctrl := NewController(logrus.NewEntry(logrus.New()), &Config{}, nil, nil,
		func(context.Context, *logrus.Entry) (volume.Volume, error) { return nil, cause })
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	waited := make(chan error, 1)
	go func() {
		_, err := ctrl.GetVolume(ctx)
		waited <- err
	}()

	// Fail and close it, as the bus does.
	if err := ctrl.Execute(ctx); !errors.Is(err, cause) {
		t.Fatalf("Execute = %v, want the construction failure", err)
	}
	if err := ctrl.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-waited; !errors.Is(err, cause) {
		t.Fatalf("waiter got %v, want the construction failure", err)
	}
	if _, err := ctrl.GetVolume(ctx); !errors.Is(err, cause) || volume.IsPermanent(err) {
		t.Fatalf("GetVolume after the close = %v, want the failure, which a new controller may retry", err)
	}
}
