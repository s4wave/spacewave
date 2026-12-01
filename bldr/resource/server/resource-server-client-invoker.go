package resource_server

import (
	"context"
	"errors"
	"runtime/pprof"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/resource"
)

// resourceServerClientInvoker scopes registrations to their publishing call.
type resourceServerClientInvoker struct {
	// mux serves the resource's methods.
	mux srpc.Invoker
	// client owns the resource generation, or is nil for attached resources.
	client *RemoteResourceClient
	// parentResourceID identifies the resource receiving the call.
	parentResourceID uint32
}

// InvokeMethod releases unpublished pending registrations when the handler
// exits. The handler runs under the pprof label rpc=service/method, so a CPU
// profile attributes resource work to the method that requested it.
func (c *resourceServerClientInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (handled bool, err error) {
	pprof.Do(strm.Context(), pprof.Labels("rpc", serviceID+"/"+methodID), func(context.Context) {
		handled, err = c.invokeMethod(serviceID, methodID, strm)
	})
	return handled, err
}

// invokeMethod forwards the call to the resource's methods.
func (c *resourceServerClientInvoker) invokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Forward attached-resource calls without adding server registration state.
	if c.client == nil {
		return c.mux.InvokeMethod(serviceID, methodID, strm)
	}

	// Bind registration and response publication to the invocation lifetime.
	resourceCtx := newResourceRPCContext(c.client, c.parentResourceID)
	defer resourceCtx.releaseUnpublished()
	resource.OnResourceRpcAbandon(strm.Context(), resourceCtx.abandon)
	childCtx := WithResourceClientContext(c.client.server.withOrigin(strm.Context()), resourceCtx)
	handled, err := c.mux.InvokeMethod(serviceID, methodID, &resourceRPCStream{
		Stream:   srpc.NewStreamWithContext(strm, childCtx),
		resource: resourceCtx,
	})

	// A call that failed after the release reports the release, so the client
	// retires its handle at the reply instead of waiting on the release notice,
	// which travels on another stream. The release removes the resource before
	// its teardown runs, so a failure the teardown caused always sees it gone.
	if err != nil && !errors.Is(err, context.Canceled) && c.client.resourceReleased(c.parentResourceID) {
		err = resource.ErrResourceReleased
	}
	return handled, err
}

// _ is a type assertion
var _ srpc.Invoker = (*resourceServerClientInvoker)(nil)
