package node_controller

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	lookup_concurrent "github.com/s4wave/spacewave/db/bucket/lookup/concurrent"
	"github.com/sirupsen/logrus"
)

// failingLookup is a lookup controller that reports the bucket handles it gets
// and fails once told to.
type failingLookup struct {
	bucket_lookup.Controller
	// fail ends Execute with its error.
	fail chan error
	// pushed receives the count of each pushed handle set.
	pushed chan int
}

// GetControllerInfo returns the identity of the controller.
func (l *failingLookup) GetControllerInfo() *controller.Info {
	return controller.NewInfo(lookup_concurrent.ConfigID, lookup_concurrent.Version, "failing lookup")
}

// Execute waits for the failure.
func (l *failingLookup) Execute(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case err := <-l.fail:
		return err
	}
}

// HandleDirective resolves nothing.
func (l *failingLookup) HandleDirective(context.Context, directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close does nothing.
func (l *failingLookup) Close() error { return nil }

// PushBucketHandles reports the handles.
func (l *failingLookup) PushBucketHandles(_ context.Context, handles []bucket.BucketHandle) {
	l.pushed <- len(handles)
}

// heldBucket is a handle to a bucket that exists.
type heldBucket struct {
	bucket.BucketHandle
	// conf is the configuration of the bucket.
	conf *bucket.Config
}

// GetExists returns true.
func (h *heldBucket) GetExists() bool { return true }

// GetBucketConfig returns the configuration.
func (h *heldBucket) GetBucketConfig() *bucket.Config { return h.conf }

// TestReplacedLookupGetsBucketHandles checks that the controller loaded after a
// lookup controller fails receives the bucket handles its predecessor had. It
// answers no lookup before they arrive.
func TestReplacedLookupGetsBucketHandles(t *testing.T) {
	// Load each lookup controller through a factory that reports it.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b, factories, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	loaded := make(chan *failingLookup, 8)
	factories.AddFactory(bus.NewBusFactory(
		b, lookup_concurrent.ConfigID, lookup_concurrent.Version,
		func() *lookup_concurrent.Config { return &lookup_concurrent.Config{} },
		func(*logrus.Entry, bus.Bus, *lookup_concurrent.Config) (controller.Controller, error) {
			lookup := &failingLookup{fail: make(chan error, 1), pushed: make(chan int, 8)}
			loaded <- lookup
			return lookup, nil
		},
	))

	// Hold the bucket in one block store.
	conf := &bucket.Config{Id: "test-bucket", Rev: 1}
	release, err := b.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		if _, ok := di.GetDirective().(bucket.BuildBucketAPI); !ok {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]bucket.BuildBucketAPIValue{&heldBucket{conf: conf}}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Track the bucket.
	c := NewController(&Config{}, le, b)
	_, lb := c.newLoadedBucket(conf.GetId())
	done := make(chan error, 1)
	go func() { done <- lb.execute(ctx) }()
	defer func() {
		cancel()
		<-done
	}()
	lb.PushBlockStore("store", false)

	// Require the handle in the first controller and in the one that replaces it.
	for i := range 2 {
		var lookup *failingLookup
		select {
		case lookup = <-loaded:
		case <-ctx.Done():
			t.Fatalf("lookup controller %d was not loaded", i)
		}
		select {
		case count := <-lookup.pushed:
			if count != 1 {
				t.Fatalf("lookup controller %d got %d handles, want 1", i, count)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("lookup controller %d got no handles", i)
		}
		lookup.fail <- errors.New("lookup failed")
	}
}
