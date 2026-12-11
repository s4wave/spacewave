package s4wave_camera

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/core/track"
	track_spacekeys "github.com/s4wave/spacewave/core/track/spacekeys"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_frametrack "github.com/s4wave/spacewave/sdk/frametrack"
)

// CameraResource watches a Camera object and plays its track.
type CameraResource struct {
	// track follows the Camera's Device and capability.
	track *s4wave_frametrack.Client
	// camera is the immutable Camera record held by the resource.
	camera *Camera
	// mux dispatches Camera resource methods.
	mux srpc.Mux
}

// NewCameraResource creates a CameraResource for a viewer's Session. When
// engineID is a Space World engine, the viewer decrypts frames the camera
// encrypts with that Space's key epochs.
func NewCameraResource(b bus.Bus, ws world.WorldState, sessionPeer peer.ID, engineID string, camera *Camera) *CameraResource {
	// Resolve the track through the Device object for each connection.
	track := s4wave_frametrack.NewClient(
		b, ws, sessionPeer, camera.GetDeviceObjectKey(), camera.GetCapabilityId(), s4wave_device.DeviceCapabilityKindCamera,
	)

	// Follow the Space's key epochs on each connection to open encrypted frames.
	if _, ok := space.SpaceIdFromEngineId(engineID); ok {
		track.WithFrameKeys(spaceFrameKeys(b, engineID), false)
	}

	// Bind the watch and track to this Camera resource.
	r := &CameraResource{track: track, camera: camera}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterCameraResourceService(mux, r)
	})
	return r
}

// spaceFrameKeys resolves the key epochs of the Space behind engineID.
func spaceFrameKeys(b bus.Bus, engineID string) s4wave_frametrack.FrameKeys {
	return func(ctx context.Context) (string, track.KeyProvider, func(), error) {
		spaceID, ring, release, err := track_spacekeys.MountSpace(ctx, b, engineID)
		if err != nil {
			return "", nil, nil, err
		}
		return spaceID, ring, release, nil
	}
}

// GetMux returns the SRPC mux for this resource.
func (r *CameraResource) GetMux() srpc.Mux {
	return r.mux
}

// WatchCamera reports the Camera and the availability of its Device.
func (r *CameraResource) WatchCamera(_ *WatchCameraRequest, strm SRPCCameraResourceService_WatchCameraStream) error {
	return r.track.WatchDevice(strm.Context(), func(device *s4wave_device.DeviceAvailability) error {
		return strm.Send(&WatchCameraResponse{Camera: r.camera.CloneVT(), Device: device})
	})
}

// WatchFrames plays the Camera's view-only track on its Device.
func (r *CameraResource) WatchFrames(_ *WatchFramesRequest, strm SRPCCameraResourceService_WatchFramesStream) error {
	return r.track.Play(strm.Context(), nil, strm.Send)
}

// _ is a type assertion.
var _ SRPCCameraResourceServiceServer = (*CameraResource)(nil)
