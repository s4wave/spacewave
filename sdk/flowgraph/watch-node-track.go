package s4wave_flowgraph

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/media/track"
	track_client "github.com/s4wave/spacewave/media/track/client"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// nodeTrackWindow bounds the units the relay holds for one watch; a viewer
// that falls behind resumes at the next group.
const nodeTrackWindow = 4

// WatchNodeTrack follows the track a node serves on a track output port, as
// the granting Session sees it. It sends the reachability of the node's Device
// first and on each change. While the Device is online and publishes the node
// as selectable, it subscribes to the track and sends Opened once the Device
// admits the subscription, then each unit in group order. A subscription that
// ends while the Device stays online sends Ended, as does a Device that stays
// online but stops offering the node; the Device's next change subscribes
// again, so a refused or ended track does not retry in a loop. A viewer that
// sees the Device offline knows the track stopped without an Ended.
//
// The node's placement is read once: the call fails when the node has no
// Device placement or no track output port named port, and a viewer calls
// again to follow a moved node.
func (r *FlowgraphResource) WatchNodeTrack(req *WatchNodeTrackRequest, strm SRPCFlowgraphResourceService_WatchNodeTrackStream) error {
	// Address the port's track and the Device it is placed on.
	ctx := strm.Context()
	nodeID, port := req.GetNodeId(), req.GetPort()
	protocolID, err := NodePortProtocolID(r.key, nodeID, port)
	if err != nil {
		return err
	}
	if r.bus == nil || r.sessionPeerID == "" {
		return errors.New("Flowgraph track requires a granting Session")
	}
	deviceKey, _, err := r.nodePortDevice(ctx, nodeID, port, "", "track output", isTrackOutput)
	if err != nil {
		return err
	}

	// Follow the Device, subscribing while it can serve the track.
	w := &nodeTrackWatch{
		ctx:          ctx,
		b:            r.bus,
		sessionPeer:  r.sessionPeerID,
		capabilityID: NodeCapabilityID(r.key, nodeID),
		protocolID:   protocolID,
		send:         strm.Send,
	}
	defer w.stop()
	return s4wave_device.WatchDeviceAvailability(ctx, r.bus, r.sessionPeerID, r.ws, deviceKey, w.follow)
}

// isTrackOutput reports whether p is an output port that carries a track.
func isTrackOutput(p *FlowgraphPort) bool {
	return p.GetDirection() == FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT &&
		strings.HasPrefix(p.GetTypeId(), "track/")
}

// nodeTrackWatch runs at most one track subscription for a WatchNodeTrack
// call, started and stopped by the Device's availability. follow runs on the
// availability watch's goroutine only, so it alone starts and stops the
// subscription; sendMtx orders the two goroutines' sends.
type nodeTrackWatch struct {
	// ctx is the call's context.
	ctx context.Context
	// b resolves the granting Session's transport.
	b bus.Bus
	// sessionPeer is the granting Session that subscribes.
	sessionPeer peer.ID
	// capabilityID is the node's capability on its Device.
	capabilityID string
	// protocolID is the track's control protocol.
	protocolID protocol.ID
	// sendMtx serializes send.
	sendMtx sync.Mutex
	// send writes one event to the viewer.
	send func(*NodeTrackEvent) error
	// cancel stops the running subscription, or is nil when none was started.
	cancel context.CancelFunc
	// done closes when the started subscription returns.
	done <-chan struct{}
}

// follow sends the Device's availability and starts or stops the
// subscription to match it.
func (w *nodeTrackWatch) follow(availability *s4wave_device.DeviceAvailability) error {
	// Report the Device, then stop the subscription unless it can serve.
	if err := w.sendEvent(&NodeTrackEvent{State: &NodeTrackEvent_Device{Device: availability}}); err != nil {
		return err
	}
	devicePeer, ok := w.servingPeer(availability)
	if !ok {
		// An offline Device shows as offline; an online one that no longer
		// offers the node ends the track it was serving.
		served := w.running()
		w.stop()
		if served && availability.GetState() == s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE {
			return w.sendEvent(&NodeTrackEvent{State: &NodeTrackEvent_Ended{Ended: &NodeTrackEnded{Error: "the Device no longer serves the node"}}})
		}
		return nil
	}
	if w.running() {
		return nil
	}

	// Subscribe until the Device goes, the track ends or the call ends.
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	w.cancel, w.done = cancel, done
	go func() {
		defer close(done)
		w.subscribe(ctx, devicePeer)
	}()
	return nil
}

// servingPeer returns the Device's peer when it is online and publishes the
// node's capability as selectable.
func (w *nodeTrackWatch) servingPeer(availability *s4wave_device.DeviceAvailability) (peer.ID, bool) {
	// The Device must be online and offer the node.
	if availability.GetState() != s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE {
		return "", false
	}
	device := availability.GetDevice()
	if !slices.ContainsFunc(device.GetCapabilities(), func(c *s4wave_device.DeviceCapability) bool {
		return c.GetId() == w.capabilityID && s4wave_device.DeviceCapabilityIsSelectable(c)
	}) {
		return "", false
	}
	id, err := peer.IDB58Decode(device.GetPeerId())
	return id, err == nil
}

// running reports whether the started subscription has not returned.
func (w *nodeTrackWatch) running() bool {
	if w.done == nil {
		return false
	}
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

// stop cancels the started subscription and waits for it to return.
func (w *nodeTrackWatch) stop() {
	if w.cancel == nil {
		return
	}
	w.cancel()
	<-w.done
	w.cancel, w.done = nil, nil
}

// subscribe runs one subscription and reports its end, unless stop or the
// call ended it.
func (w *nodeTrackWatch) subscribe(ctx context.Context, devicePeer peer.ID) {
	// Relay the open and each unit, then report an end the watch did not cause.
	opened := func(stream.Stream) error {
		return w.sendEvent(&NodeTrackEvent{State: &NodeTrackEvent_Opened{Opened: &track.Opened{}}})
	}
	recv := func(packet *track.Packet) error {
		unit := &NodeTrackUnit{Format: packet.Header.GetFormat(), Frame: packet.Frame}
		return w.sendEvent(&NodeTrackEvent{State: &NodeTrackEvent_Unit{Unit: unit}})
	}
	err := track_client.Subscribe(ctx, w.b, w.sessionPeer, devicePeer, w.protocolID, nodeTrackWindow, opened, recv)
	if ctx.Err() != nil {
		return
	}
	ended := &NodeTrackEnded{}
	if err != nil {
		ended.Error = err.Error()
	}
	_ = w.sendEvent(&NodeTrackEvent{State: &NodeTrackEvent_Ended{Ended: ended}})
}

// sendEvent writes ev to the viewer in order with the other goroutine's sends.
func (w *nodeTrackWatch) sendEvent(ev *NodeTrackEvent) error {
	w.sendMtx.Lock()
	defer w.sendMtx.Unlock()
	return w.send(ev)
}
