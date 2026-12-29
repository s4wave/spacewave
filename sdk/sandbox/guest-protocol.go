package s4wave_sandbox

import (
	"context"
	"slices"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// guestServices lists the guest services and methods a Space writer on another
// Device may call. Mount and ForwardSpaceRPC stay between the guest and the
// Device that hosts it: the first would let a caller cover the guest's
// filesystem with its own, and the second carries the host's Space access.
var guestServices = map[string][]string{
	"os.guestbridge.GuestBridgeService": {
		"Ping",
		"Exec",
		"AttachTerminal",
	},
	"os.guestbridge.GuestUIInspectionService": {
		"CaptureRegion",
		"ReadAccessibilityTree",
		"TunnelCDP",
		"InjectInput",
		"ReleaseAllInput",
		"StreamDisplay",
		"StreamInput",
	},
}

// GuestMethodAllowed reports whether another Device may call a guest method.
func GuestMethodAllowed(serviceID, methodID string) bool {
	return slices.Contains(guestServices[serviceID], methodID)
}

// GuestProtocolID returns the Bifrost stream protocol ID for calls to the guest
// of the sandbox at objectKey of the Space spaceID. Each stream carries one RPC.
// It hashes both, so two sandboxes on one Device never share a protocol.
func GuestProtocolID(spaceID, objectKey string) protocol.ID {
	return protocol.ID("alpha/sandbox/guest/1/" + hashSandbox(spaceID, objectKey))
}

// guestHandler serves one guest service on the viewer's SandboxResource by
// forwarding each call to the Device that hosts the sandbox.
type guestHandler struct {
	// r is the viewer's sandbox resource.
	r *SandboxResource
	// serviceID identifies the forwarded guest service.
	serviceID string
}

// registerGuestServices adds every forwarded guest service to mux.
func (r *SandboxResource) registerGuestServices(mux srpc.Mux) error {
	for serviceID := range guestServices {
		if err := mux.Register(&guestHandler{r: r, serviceID: serviceID}); err != nil {
			return err
		}
	}
	return nil
}

// GetServiceID returns the forwarded guest service.
func (h *guestHandler) GetServiceID() string {
	return h.serviceID
}

// GetMethodIDs returns the guest methods a viewer may call.
func (h *guestHandler) GetMethodIDs() []string {
	return slices.Clone(guestServices[h.serviceID])
}

// InvokeMethod forwards one call over a stream that the viewer's Session
// authenticates and the hosting Device authorizes. It carries only the call's
// messages: the guest never learns who called or how. The stream closes with
// strm, and strm fails when the stream closes.
func (h *guestHandler) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Refuse a method that must not leave the hosting Device.
	if serviceID != h.serviceID || !GuestMethodAllowed(serviceID, methodID) {
		return false, nil
	}
	if serviceID == guestbridge.SRPCGuestUIInspectionServiceServiceID && methodID == "TunnelCDP" {
		return true, h.r.relayHostCDP(strm)
	}

	// Borrow the route to the hosting Device for the length of the call.
	ctx, cancel := context.WithCancel(strm.Context())
	defer cancel()
	client, release, err := h.r.openHostClient(ctx, GuestProtocolID, cancel)
	if err != nil {
		return true, err
	}
	defer release()
	return srpc.NewClientInvoker(client).InvokeMethod(serviceID, methodID, &boundStream{Stream: strm, ctx: ctx})
}

// boundStream is a stream whose calls also end when the Session transport does.
type boundStream struct {
	srpc.Stream
	// ctx ends with the stream or the transport.
	ctx context.Context
}

// Context returns the narrower lifetime.
func (s *boundStream) Context() context.Context {
	return s.ctx
}

// _ is a type assertion
var _ srpc.Handler = (*guestHandler)(nil)
