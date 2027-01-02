// Package s4wave_frametrack connects viewers to tracks served by Device capabilities.
package s4wave_frametrack

import (
	"context"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/track"
	track_client "github.com/s4wave/spacewave/media/track/client"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// relayOpenTimeout bounds how long Play waits for a relay to accept the
// subscription. Opening a stream waits for a link as long as its context
// lives, so without the bound an offline relay would hide a reachable Device.
const relayOpenTimeout = 5 * time.Second

// Client resolves a frame track from its Device object and capability.
type Client struct {
	// b resolves the transport running the viewer's Session.
	b bus.Bus
	// ws is the viewer's granted World state.
	ws world.WorldState
	// sessionPeer is the local Session identity of the viewer.
	sessionPeer peer.ID
	// deviceKey references the Device object serving the track.
	deviceKey string
	// capabilityID selects the capability on the Device.
	capabilityID string
	// kind is the kind of capability the viewer can open.
	kind string
	// frameKeys resolves the Space keys that decrypt encrypted frames. Nil
	// plays only unencrypted tracks.
	frameKeys FrameKeys
	// requireEncrypted rejects unencrypted frames.
	requireEncrypted bool
}

// FrameKeys resolves, for one Play call, the Space ID and key provider that
// decrypt Space-epoch encrypted frames. release ends the provider.
type FrameKeys func(ctx context.Context) (spaceID string, keys track.KeyProvider, release func(), err error)

// NewClient uses the viewer's Session and World to follow the named Device.
func NewClient(b bus.Bus, ws world.WorldState, sessionPeer peer.ID, deviceKey, capabilityID, kind string) *Client {
	return &Client{b: b, ws: ws, sessionPeer: sessionPeer, deviceKey: deviceKey, capabilityID: capabilityID, kind: kind}
}

// WithFrameKeys makes Play decrypt Space-epoch encrypted frames with the keys
// frameKeys resolves. Unencrypted frames still play unless requireEncrypted
// is set. It returns c.
func (c *Client) WithFrameKeys(frameKeys FrameKeys, requireEncrypted bool) *Client {
	c.frameKeys, c.requireEncrypted = frameKeys, requireEncrypted
	return c
}

// WatchDevice reports the Device's reachability from the viewer's Session.
func (c *Client) WatchDevice(ctx context.Context, send func(*s4wave_device.DeviceAvailability) error) error {
	return s4wave_device.WatchDeviceAvailability(ctx, c.b, c.sessionPeer, c.ws, c.deviceKey, send)
}

// Play opens the track and delivers its pictures through send until either end
// closes. If recv is supplied, it supplies the input of this same resource
// call. The resource stream must release a blocked recv when the call ends.
func (c *Client) Play(
	ctx context.Context,
	recv func() (*frametrack.Input, error),
	send func(*frametrack.FrameEvent) error,
) error {
	// A failed input forward ends the subscription with its cause.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Read the Device and find the protocol its capability serves.
	devicePeer, protocolID, err := c.resolveLink(ctx)
	if err != nil {
		return err
	}

	// Resolve the Space keys this call decrypts frames with.
	spaceID, keys, releaseKeys := c.resolveFrameKeys(ctx)
	defer releaseKeys()

	// Serialize outgoing FrameEvent writes across video pictures and cursor updates.
	var sendMtx sync.Mutex
	sendEvent := func(ev *frametrack.FrameEvent) error {
		sendMtx.Lock()
		defer sendMtx.Unlock()
		return send(ev)
	}

	// Start the resource's input only after the control stream is accepted.
	opened := func(control stream.Stream) error {
		if err := sendEvent(&frametrack.FrameEvent{State: &frametrack.FrameEvent_Opened{Opened: &track.Opened{}}}); err != nil {
			return err
		}
		if recv != nil {
			go forwardInput(ctx, control, recv, cancel)
		}
		return nil
	}

	// Read server-to-client CursorImage and AudioFrame events on the control stream.
	readControlEvents := func(control io.ReadWriteCloser) {
		session := stream_packet.NewSession(control, track.MaxControlMessageSize)
		for {
			ev := new(frametrack.FrameEvent)
			if err := session.RecvMsg(ev); err != nil {
				return
			}
			switch ev.GetState().(type) {
			case *frametrack.FrameEvent_Cursor, *frametrack.FrameEvent_Audio:
				if err := sendEvent(ev); err != nil {
					cancel(err)
					return
				}
			}
		}
	}

	// Only the subscription's loop writes pictures to the RPC. Each
	// subscription starts a decryptor at its first group.
	subscribe := func(ctx context.Context, targetPeer peer.ID, targetProto protocol.ID, onOpened func(stream.Stream) error) error {
		dec := track.NewDecryptor(spaceID, keys)
		if c.requireEncrypted {
			dec.RequireEncrypted()
		}
		return SubscribePicturesWithControl(
			ctx, c.b, c.sessionPeer, targetPeer, targetProto, 4, dec, onOpened, readControlEvents,
			func(picture *frametrack.FramePacket) error {
				return sendEvent(&frametrack.FrameEvent{State: &frametrack.FrameEvent_Frame{Frame: picture}})
			},
		)
	}

	// Prefer a live track-relay connected to this node, falling back to the
	// source Device if the relay does not open in time.
	if relayPeer, relayProto, ok := c.resolveRelay(ctx, devicePeer); ok {
		relayCtx, cancelRelay := context.WithCancel(ctx)
		defer cancelRelay()
		openTimer := time.AfterFunc(relayOpenTimeout, cancelRelay)
		defer openTimer.Stop()
		wasOpened := false
		err := subscribe(relayCtx, relayPeer, relayProto, func(control stream.Stream) error {
			// A timer that already fired ends this subscription. Its cancelRelay
			// may not have run yet, so cancel here or the cause could be nil.
			if !openTimer.Stop() {
				cancelRelay()
				return context.Cause(relayCtx)
			}
			wasOpened = true
			return opened(control)
		})
		if err == nil || wasOpened || ctx.Err() != nil {
			return err
		}
	}
	return subscribe(ctx, devicePeer, protocolID, opened)
}

// SubscribePictures subscribes through localPeer's Session to the track
// remotePeer serves on id, authenticates and decrypts each frame with dec,
// and passes each picture to send in order. A frame dec rejects, such as one
// a relay tampered with, ends the subscription with the cause. Its other
// arguments and results are those of track_client.Subscribe.
func SubscribePictures(
	ctx context.Context,
	b bus.Bus,
	localPeer, remotePeer peer.ID,
	id protocol.ID,
	window int,
	dec *track.Decryptor,
	opened func(control stream.Stream) error,
	send func(*frametrack.FramePacket) error,
) error {
	return SubscribePicturesWithControl(ctx, b, localPeer, remotePeer, id, window, dec, opened, nil, send)
}

// SubscribePicturesWithControl behaves like SubscribePictures and passes
// onControlRead to track_client.SubscribeWithControl so display subscriptions
// receive server-to-client cursor-plane updates on the existing control stream.
func SubscribePicturesWithControl(
	ctx context.Context,
	b bus.Bus,
	localPeer, remotePeer peer.ID,
	id protocol.ID,
	window int,
	dec *track.Decryptor,
	opened func(control stream.Stream) error,
	onControlRead func(control io.ReadWriteCloser),
	send func(*frametrack.FramePacket) error,
) error {
	var pictures frametrack.Pictures
	return track_client.SubscribeWithControl(ctx, b, localPeer, remotePeer, id, window, opened, onControlRead, func(packet *track.Packet) error {
		// Open the frame before it reaches the picture decoder.
		packet, err := dec.DecryptPacket(ctx, packet)
		if err != nil {
			return errors.Wrap(err, "reject track frame")
		}

		// Forward each picture of a decodable group with local receive time.
		picture := pictures.Packet(packet)
		if picture == nil {
			return nil
		}
		picture.ReceivedAtUs = time.Now().UnixMicro()
		return send(picture)
	})
}

// resolveFrameKeys resolves the Space keys of one Play call. A viewer without
// keys still plays unencrypted tracks; an encrypted frame then fails with the
// resolution error.
func (c *Client) resolveFrameKeys(ctx context.Context) (string, track.KeyProvider, func()) {
	// Play unencrypted tracks only when no key resolver is configured.
	if c.frameKeys == nil {
		return "", nil, func() {}
	}

	// Report a failed resolution on the first encrypted frame.
	spaceID, keys, release, err := c.frameKeys(ctx)
	if err != nil {
		return "", failedKeys{err: err}, func() {}
	}
	return spaceID, keys, release
}

// failedKeys is a KeyProvider that reports why the Space keys are missing.
type failedKeys struct {
	// err is the key resolution failure.
	err error
}

// CurrentKey returns the key resolution failure.
func (k failedKeys) CurrentKey(context.Context) (uint64, []byte, error) {
	return 0, nil, errors.Wrap(k.err, "resolve space frame keys")
}

// KeyForEpoch returns the key resolution failure.
func (k failedKeys) KeyForEpoch(context.Context, uint64) ([]byte, error) {
	return nil, errors.Wrap(k.err, "resolve space frame keys")
}

// resolveRelay finds a running track-relay node connected to this capability's
// Flowgraph node on another Device.
func (c *Client) resolveRelay(ctx context.Context, directPeer peer.ID) (peer.ID, protocol.ID, bool) {
	// Only Flowgraph-placed capabilities can have downstream relay nodes.
	flowgraphKey, nodeID, ok := s4wave_flowgraph.ParseNodeCapabilityID(c.capabilityID)
	if !ok {
		return "", "", false
	}
	fg, err := world.LookupObjectBody[s4wave_flowgraph.Flowgraph](ctx, c.ws, flowgraphKey)
	if err != nil {
		return "", "", false
	}
	placements, err := s4wave_flowgraph.ReadPlacements(ctx, c.ws, flowgraphKey)
	if err != nil {
		return "", "", false
	}

	// Inspect connections leaving nodeID for an enabled track-relay on another Device.
	for _, conn := range fg.GetConnections() {
		if conn.GetOutputNode() != nodeID {
			continue
		}
		targetID := conn.GetInputNode()
		target := fg.GetNodes()[targetID]
		if target == nil || target.GetTypeId() != s4wave_flowgraph.TrackRelayNodeTypeID {
			continue
		}
		for _, pl := range placements[targetID].GetCopies() {
			if pl.GetKind() != s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE || pl.GetObjectKey() == "" {
				continue
			}
			relayDevice, err := world.LookupObjectBody[s4wave_device.Device](ctx, c.ws, pl.GetObjectKey())
			if err != nil {
				continue
			}
			relayPeer, err := peer.IDB58Decode(relayDevice.GetPeerId())
			if err != nil || relayPeer == c.sessionPeer || relayPeer == directPeer {
				continue
			}
			relayCapID := s4wave_flowgraph.NodeCapabilityID(flowgraphKey, targetID)
			for _, cap := range relayDevice.GetCapabilities() {
				if cap.GetId() != relayCapID || !s4wave_device.DeviceCapabilityIsSelectable(cap) {
					continue
				}
				relayProto := protocol.ID(cap.GetLink().GetProtocolId())
				if relayProto.Validate() == nil {
					return relayPeer, relayProto, true
				}
			}
		}
	}
	return "", "", false
}

// resolveLink reads the peer and control protocol of the selected capability.
func (c *Client) resolveLink(ctx context.Context) (peer.ID, protocol.ID, error) {
	// Use the current Device record so re-enrolling needs no object edit.
	device, err := world.LookupObjectBody[s4wave_device.Device](ctx, c.ws, c.deviceKey)
	if err != nil {
		return "", "", err
	}
	devicePeer, err := peer.IDB58Decode(device.GetPeerId())
	if err != nil {
		return "", "", errors.Wrap(err, "frame track Device peer ID")
	}

	// Require the capability the viewer was opened on to be running.
	capabilities := device.GetCapabilities()
	index := slices.IndexFunc(capabilities, func(capability *s4wave_device.DeviceCapability) bool {
		return capability.GetId() == c.capabilityID && capability.GetKind() == c.kind
	})
	if index < 0 {
		return "", "", errors.Errorf("the Device does not publish this %s", c.kind)
	}
	capability := capabilities[index]
	if !s4wave_device.DeviceCapabilityIsSelectable(capability) {
		return "", "", errors.Errorf("the Device's %s is not running: %s", c.kind, capability.GetDetail())
	}

	// Open only the control protocol this capability declares.
	id := protocol.ID(capability.GetLink().GetProtocolId())
	if err := id.Validate(); err != nil {
		return "", "", errors.Wrap(err, "frame track control protocol")
	}
	return devicePeer, id, nil
}

// forwardInput forwards events in order while the subscription is open.
// The resource call ends the recv side when Play returns.
func forwardInput(
	ctx context.Context,
	control stream.Stream,
	recv func() (*frametrack.Input, error),
	cancel context.CancelCauseFunc,
) {
	// Reuse one packet framing session across the control stream lifetime.
	inputs := frametrack.NewInputStream(control)
	for {
		// A viewer may stop sending input and keep reading its picture.
		input, err := recv()
		if errors.Is(err, io.EOF) || ctx.Err() != nil {
			return
		}
		if err != nil {
			cancel(err)
			return
		}

		// Forward only while the same admitted control stream is live.
		if err := inputs.Write(input); err != nil {
			cancel(err)
			return
		}
	}
}

// _ is a type assertion.
var _ track.KeyProvider = failedKeys{}
