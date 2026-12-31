package resource_world

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

// ResourceLease runs release after an owning resource and every resource
// registered through its RPCs, recursively, have been released.
//
// Adopted child resources can outlive their parent resource, so state shared
// with those children stays open until the last of them is released.
type ResourceLease struct {
	refs    atomic.Int64
	release func()
}

// NewResourceLease constructs a lease holding one reference for the owner,
// which drops it with Release. release runs once, even if a registration that
// lost the race with the last release briefly takes a reference again.
func NewResourceLease(release func()) *ResourceLease {
	l := &ResourceLease{release: sync.OnceFunc(release)}
	l.refs.Store(1)
	return l
}

// acquire adds a reference to the lease.
func (l *ResourceLease) acquire() {
	l.refs.Add(1)
}

// Release drops a reference and runs release after the last one.
func (l *ResourceLease) Release() {
	if l.refs.Add(-1) == 0 {
		l.release()
	}
}

// WrapInvoker registers resources created by calls to inv under the lease.
func (l *ResourceLease) WrapInvoker(inv srpc.Invoker) srpc.Invoker {
	return &resourceLeaseInvoker{lease: l, inv: inv}
}

// WrapContext registers resources created by a direct call with ctx under the
// lease.
func (l *ResourceLease) WrapContext(ctx context.Context) context.Context {
	resourceCtx := resource_server.GetResourceClientContext(ctx)
	if resourceCtx == nil {
		return ctx
	}
	return resource_server.WithResourceClientContext(ctx, &resourceLeaseContext{ResourceClientContext: resourceCtx, lease: l})
}

// resourceLeaseInvoker attaches a lease to the resource context of each call.
type resourceLeaseInvoker struct {
	lease *ResourceLease
	inv   srpc.Invoker
}

// InvokeMethod invokes the method with a leased resource context.
func (i *resourceLeaseInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	strm = &resourceLeaseStream{Stream: strm, ctx: i.lease.WrapContext(strm.Context())}
	return i.inv.InvokeMethod(serviceID, methodID, strm)
}

// resourceLeaseStream overrides the stream context.
type resourceLeaseStream struct {
	srpc.Stream
	ctx context.Context
}

// Context returns the leased stream context.
func (s *resourceLeaseStream) Context() context.Context {
	return s.ctx
}

// resourceLeaseContext holds a lease reference for each child resource.
type resourceLeaseContext struct {
	resource_server.ResourceClientContext
	lease *ResourceLease
}

// AddResource adds a child resource holding a lease reference.
func (c *resourceLeaseContext) AddResource(mux srpc.Invoker, releaseFn func()) (uint32, error) {
	return c.AddResourceValue(mux, nil, releaseFn)
}

// AddResourceValue adds a child resource value holding a lease reference.
func (c *resourceLeaseContext) AddResourceValue(mux srpc.Invoker, value any, releaseFn func()) (uint32, error) {
	c.lease.acquire()
	id, err := c.ResourceClientContext.AddResourceValue(c.lease.WrapInvoker(mux), value, func() {
		if releaseFn != nil {
			releaseFn()
		}
		c.lease.Release()
	})
	if err != nil {
		c.lease.Release()
		return 0, err
	}
	return id, nil
}

// _ is a type assertion
var (
	_ srpc.Invoker                          = (*resourceLeaseInvoker)(nil)
	_ resource_server.ResourceClientContext = (*resourceLeaseContext)(nil)
)
