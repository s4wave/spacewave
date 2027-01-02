package bucket_setup

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/sirupsen/logrus"
)

// TestExecuteCompletesWithoutBuckets checks that a controller with no usable
// bucket configuration ends execution instead of waiting for cancellation.
func TestExecuteCompletesWithoutBuckets(t *testing.T) {
	// Configure one entry without a bucket config, which is skipped.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c := NewController(logrus.NewEntry(logrus.New()), nil, &Config{
		ApplyBucketConfigs: []*ApplyBucketConfig{{}},
	})

	// Expect Execute to finish before the deadline.
	if err := c.Execute(ctx); err != nil {
		t.Fatalf("expected completion, got %v", err)
	}
}

// TestExecuteHoldsOneSetOfDirectives checks that a restarted controller holds
// the directives of its last Execute only, and none once it closed.
func TestExecuteHoldsOneSetOfDirectives(t *testing.T) {
	// Build the controller of one bucket on a bus without volumes.
	ctx, le := t.Context(), logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := bucket.NewConfig("test-bucket", 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := NewController(le, b, &Config{ApplyBucketConfigs: []*ApplyBucketConfig{{Config: conf}}})

	// Execute it again and again, as the bus does after an error.
	held := 0
	for n := range 3 {
		if err := c.Execute(ctx); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			held = len(c.refs)
		}
		if len(c.refs) != held || held == 0 {
			t.Fatalf("execute %d holds %d releases, want the %d of one", n, len(c.refs), held)
		}
	}

	// Close it, and expect an Execute that ends later to hold nothing.
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Execute(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.refs) != 0 {
		t.Fatalf("closed controller holds %d releases", len(c.refs))
	}
}
