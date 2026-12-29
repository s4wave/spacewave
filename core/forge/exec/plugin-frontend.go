//go:build !js && !tinygo

package space_exec

import (
	"context"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
)

// PluginFrontend retains the compiler while its authoring Watch is open.
// Fetch and Send borrow that lifetime. Ending Watch ends the execution grant.
type PluginFrontend struct {
	// service owns compiler state and the Vite transport.
	service frontend.SRPCFrontendServer
	// stop cancels the enclosing Forge handler after the author detaches.
	stop context.CancelFunc
	// bcast guards the single authoring Watch admission.
	bcast broadcast.Broadcast
	// attached prevents a second stream from taking over the same attachment.
	attached bool
}

// NewPluginFrontend binds one compiler to its authoring attachment lifetime.
func NewPluginFrontend(service frontend.SRPCFrontendServer, stop context.CancelFunc) *PluginFrontend {
	return &PluginFrontend{service: service, stop: stop}
}

// Watch owns the attachment until its stream ends, including startup failure.
func (f *PluginFrontend) Watch(request *frontend.WatchRequest, stream frontend.SRPCFrontend_WatchStream) error {
	// Claim the single authoring attachment slot under the broadcast lock.
	var attached bool
	f.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		attached = f.attached
		f.attached = true
	})
	if attached {
		return errors.New("frontend authoring attachment is already in use")
	}
	defer f.stop()
	return f.service.Watch(request, stream)
}

// Send forwards a message to the retained compiler's current session.
func (f *PluginFrontend) Send(ctx context.Context, request *frontend.SendRequest) (*frontend.SendResponse, error) {
	return f.service.Send(ctx, request)
}

// Fetch forwards module requests through the existing compiler service.
func (f *PluginFrontend) Fetch(stream frontend.SRPCFrontend_FetchStream) error {
	return f.service.Fetch(stream)
}

// Invoke forwards module runner requests through the existing compiler service.
func (f *PluginFrontend) Invoke(ctx context.Context, request *frontend.InvokeRequest) (*frontend.InvokeResponse, error) {
	return f.service.Invoke(ctx, request)
}

// _ is a type assertion
var _ frontend.SRPCFrontendServer = (*PluginFrontend)(nil)
