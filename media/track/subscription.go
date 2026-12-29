package track

import (
	"io"

	"github.com/pkg/errors"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// MaxControlMessageSize bounds each packet on the subscription control stream,
// including the packets a codec sends after the subscription, such as input.
const MaxControlMessageSize = 4096

// ReadSubscription reads the subscription from a control stream.
func ReadSubscription(control io.ReadWriteCloser) (*Subscription, error) {
	// Read and validate the viewer's subscription identifier.
	session := stream_packet.NewSession(control, MaxControlMessageSize)
	subscription := new(Subscription)
	if err := session.RecvMsg(subscription); err != nil {
		return nil, err
	}
	if subscription.GetSubscriptionId() == "" {
		return nil, errors.New("track subscription ID is empty")
	}
	return subscription, nil
}

// WriteSubscription sends a subscription on a control stream.
func WriteSubscription(control io.ReadWriteCloser, subscription *Subscription) error {
	// Reject a subscription the receiver cannot accept.
	if subscription.GetSubscriptionId() == "" || subscription.SizeVT() > MaxControlMessageSize {
		return errors.New("track subscription ID is empty or too large")
	}

	// Send the subscription using the same packet framing as group messages.
	return stream_packet.NewSession(control, MaxControlMessageSize).SendMsg(subscription)
}

// ReadAccepted waits for the Device to accept the subscription on control.
func ReadAccepted(control io.ReadWriteCloser) error {
	return stream_packet.NewSession(control, MaxControlMessageSize).RecvMsg(new(Opened))
}

// WriteAccepted acknowledges a subscription the Device has admitted.
func WriteAccepted(control io.ReadWriteCloser) error {
	return stream_packet.NewSession(control, MaxControlMessageSize).SendMsg(new(Opened))
}
