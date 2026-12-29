//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/os/guestbridge"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
)

// startSandboxGuestHandler lets the Space's writers on other Devices call the
// sandbox's guest, such as its browser's DevTools connection. It serves them as
// startSandboxStreams does, until the returned function stops it.
func startSandboxGuestHandler(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	peerID peer.ID,
	spaceID string,
	objKey string,
	attacher *guestAttacher,
) func() {
	return startSandboxStreams(
		ctx, le.WithField("sandbox", objKey), b, peerID, spaceID,
		s4wave_sandbox.GuestProtocolID(spaceID, objKey),
		&guestInvoker{attacher: attacher, name: objKey},
	)
}

// guestInvoker forwards allowed calls to the guest of one running sandbox. The
// call reaches the guest as plain messages, without the caller's identity or any
// credential of this Device.
type guestInvoker struct {
	// attacher reaches the guest, waiting for one that still boots.
	attacher *guestAttacher
	// name labels the attachment.
	name string
}

// InvokeMethod forwards one call. It reports false for a method that other
// Devices may not call, which the caller sees as unimplemented.
func (i *guestInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Refuse the method before attaching to the guest.
	if !s4wave_sandbox.GuestMethodAllowed(serviceID, methodID) {
		return false, nil
	}
	if serviceID == guestbridge.SRPCGuestUIInspectionServiceServiceID && methodID == "TunnelCDP" {
		return true, i.relayCDP(strm)
	}

	// Attach to the guest for the length of this call.
	sess, err := i.attacher.attach(strm.Context(), &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_GUEST_BRIDGE,
		Name: i.name,
	})
	if err != nil {
		return true, err
	}
	if sess.CloseAttachment != nil {
		defer func() { _ = sess.CloseAttachment() }()
	}
	if sess.GuestClient == nil {
		return true, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "sandbox runtime returned no guest client")
	}
	return srpc.NewClientInvoker(sess.GuestClient).InvokeMethod(serviceID, methodID, strm)
}

// relayCDP validates the CDP OPEN handshake and payload bounds on the hosting
// Device before attaching to the live sandbox runtime, and releases the guest
// attachment once the tunnel ends.
func (i *guestInvoker) relayCDP(strm srpc.Stream) error {
	var closeAttach func() error
	defer func() {
		if closeAttach != nil {
			_ = closeAttach()
		}
	}()
	return guestbridge.RelayCDPStream(
		strm.Context(),
		strm,
		func(relayCtx context.Context) (guestbridge.SRPCGuestUIInspectionService_TunnelCDPClient, error) {
			// Attach to the live sandbox guest bridge and open its CDP tunnel.
			sess, err := i.attacher.attach(relayCtx, &forge_sandbox.Attachment{
				Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_GUEST_BRIDGE,
				Name: i.name,
			})
			if err != nil {
				return nil, err
			}
			closeAttach = sess.CloseAttachment
			if sess.GuestClient == nil {
				return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "sandbox runtime returned no guest client")
			}
			return guestbridge.NewSRPCGuestUIInspectionServiceClient(sess.GuestClient).TunnelCDP(relayCtx)
		},
	)
}

// _ is a type assertion.
var _ srpc.Invoker = (*guestInvoker)(nil)
