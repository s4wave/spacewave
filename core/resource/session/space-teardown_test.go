package resource_session_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// teardownTrackingResourceCtx records registered child resources and their
// release callbacks for real SessionResource.CreateSpace lifecycle tests.
type teardownTrackingResourceCtx struct {
	resource_server.ResourceClientContext
	nextID   uint32
	releases map[uint32]func()
	values   map[uint32]any
}

// AddResource stores mux's release callback under a fresh resource ID.
func (c *teardownTrackingResourceCtx) AddResource(mux srpc.Invoker, release func()) (uint32, error) {
	return c.AddResourceValue(mux, nil, release)
}

// AddResourceValue stores value and its release callback under a fresh resource ID.
func (c *teardownTrackingResourceCtx) AddResourceValue(_ srpc.Invoker, value any, release func()) (uint32, error) {
	c.nextID++
	id := c.nextID
	if c.releases == nil {
		c.releases = make(map[uint32]func())
	}
	if c.values == nil {
		c.values = make(map[uint32]any)
	}
	c.releases[id] = release
	c.values[id] = value
	return id, nil
}

// ReleaseResource invokes and removes the release callback for resourceID.
func (c *teardownTrackingResourceCtx) ReleaseResource(resourceID uint32) bool {
	rel, ok := c.releases[resourceID]
	if !ok {
		return false
	}
	delete(c.releases, resourceID)
	delete(c.values, resourceID)
	if rel != nil {
		rel()
	}
	return true
}

// TestSessionSpaceMountsCloseRegisteredSpaceServices verifies that both
// SessionResource.MountSpace and SessionResource.CreateSpace invoke registered
// SpaceServiceRegistrar OnClose hooks when the mounted SpaceResource is released.
func TestSessionSpaceMountsCloseRegisteredSpaceServices(t *testing.T) {
	// Start a session testbed with a SpaceServiceRegistrar tracking OnClose calls.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	acc := env.accessAccount(ctx, t, sessRef)
	env.createSpaceOnAccount(ctx, t, acc, "Teardown")
	sessResource := env.buildSessionResource(ctx, t, sessRef)

	var closed atomic.Int32
	unreg := resource_space.RegisterSpaceServiceRegistrar(func(r *resource_space.SpaceResource, _ srpc.Mux) error {
		r.OnClose(func() {
			closed.Add(1)
		})
		return nil
	})
	t.Cleanup(unreg)

	// 1. MountSpace (background-plugin path) must invoke OnClose on release.
	_, releaseMount, err := sessResource.MountSpace(ctx, "teardown-id")
	if err != nil {
		t.Fatalf("MountSpace: %v", err)
	}
	if got := closed.Load(); got != 0 {
		t.Fatalf("OnClose ran before MountSpace release: count=%d", got)
	}
	releaseMount()
	if got := closed.Load(); got != 1 {
		t.Fatalf("MountSpace release expected OnClose count 1, got %d", got)
	}

	// 2. CreateSpace (mountSpaceResponse path) must invoke OnClose when the body resource is released.
	resCtx := &teardownTrackingResourceCtx{}
	createCtx := resource_server.WithResourceClientContext(ctx, resCtx)
	resp, err := sessResource.CreateSpace(createCtx, &s4wave_session.CreateSpaceRequest{
		SpaceName: "CreatedTeardown",
	})
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	t.Cleanup(func() {
		resCtx.ReleaseResource(resp.GetMountedSharedObject().GetResourceId())
		resCtx.ReleaseResource(resp.GetSpaceWorldResourceId())
		resCtx.ReleaseResource(resp.GetSharedObjectBodyResourceId())
	})
	if got := closed.Load(); got != 1 {
		t.Fatalf("OnClose ran before CreateSpace body release: count=%d", got)
	}
	if !resCtx.ReleaseResource(resp.GetSharedObjectBodyResourceId()) {
		t.Fatal("expected SharedObjectBodyResourceId release")
	}
	if got := closed.Load(); got != 2 {
		t.Fatalf("CreateSpace body release expected OnClose count 2, got %d", got)
	}
}
