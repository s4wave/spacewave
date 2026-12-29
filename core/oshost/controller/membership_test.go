//go:build !js

package oshost_controller

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus/inmem"
	dc "github.com/aperturerobotics/controllerbus/directive/controller"

	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/sirupsen/logrus"
)

// TestMembershipFailureFencesMount exercises withdrawal while a stream is
// running and a late failure callback after a replacement has arrived.
func TestMembershipFailureFencesMount(t *testing.T) {
	first, next := new(resource_space.SpaceResource), new(resource_space.SpaceResource)
	c := &Controller{le: logrus.NewEntry(logrus.New()), active: make(map[*activeOSStream]struct{}), spaceChanged: make(chan struct{}, 1)}
	c.setSpaceResource(first)
	var canceled, closed int
	stream := &activeOSStream{cancel: func() { canceled++ }, closeConn: func() { closed++ }}
	if !c.trackActiveStream(stream, first) {
		t.Fatal("initial admission failed")
	}
	c.failMembershipWatch(first)
	if canceled != 1 || closed != 1 || c.trackActiveStream(stream, first) {
		t.Fatal("failed watch did not fence current and future streams")
	}
	c.setSpaceResource(next)
	c.failMembershipWatch(first)
	if c.trackActiveStream(stream, first) || !c.trackActiveStream(stream, next) {
		t.Fatal("stale mount admission or replacement refused")
	}
}

// TestConcurrentColdLookupRetriesFailedMount verifies that a failed first
// acquisition is released and the next clients share one persistent body.
func TestConcurrentColdLookupRetriesFailedMount(t *testing.T) {
	le := logrus.NewEntry(logrus.New())
	b := inmem.NewBus(dc.NewController(t.Context(), le))
	const id = "01ma72avpxsrv258dne8q9nbqb"
	c, err := NewController(le, b, b, nil, id)
	if err != nil {
		t.Fatal(err)
	}
	var calls, released atomic.Int32
	body := new(resource_space.SpaceResource)
	started, resume := make(chan struct{}), make(chan struct{})
	remove, err := resource_space.RegisterServedOSServices(b, id, "host", func(ctx context.Context, _ func()) (*resource_space.SpaceResource, func(), error) {
		switch calls.Add(1) {
		case 1:
			return nil, nil, errors.New("temporary mount failure")
		case 2:
			close(started)
		}
		select {
		case <-resume:
			return body, func() { released.Add(1) }, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	defer c.Close()
	if got, err := c.resolveSpaceResource(t.Context(), "host"); err == nil || got != nil {
		t.Fatal("first attempt succeeded")
	}

	// Block the resolver while all clients start, then release them together.
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			got, err := c.resolveSpaceResource(t.Context(), "host")
			if err == nil && got != body {
				err = errors.New("unexpected body")
			}
			results <- err
		}()
	}
	select {
	case <-started:
		close(resume)
	case err := <-results:
		t.Fatalf("premature return: %v", err)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 || released.Load() != 0 {
		t.Fatalf("acquired %d times, released %d", calls.Load(), released.Load())
	}
}
