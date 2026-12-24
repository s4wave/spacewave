package resource_space

import (
	"context"
	"sync"

	controller_exec "github.com/aperturerobotics/controllerbus/controller/exec"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// recordingPluginHostServer is a parent plugin host that records LoadPlugin
// calls and holds each load for its stream lifetime.
type recordingPluginHostServer struct {
	// requests receives each LoadPlugin request.
	requests chan *bldr_plugin.LoadPluginRequest
	// released closes when a LoadPlugin stream ends.
	released chan struct{}
	// status receives each status snapshot WatchPluginStatus sends.
	status chan *bldr_plugin.PluginStatusSnapshot
	// restarts receives each RestartPlugin request.
	restarts chan *bldr_plugin.RestartPluginRequest
	// once closes released.
	once sync.Once
}

// newRecordingPluginHostServer constructs a recording plugin host.
func newRecordingPluginHostServer() *recordingPluginHostServer {
	return &recordingPluginHostServer{
		requests: make(chan *bldr_plugin.LoadPluginRequest, 1),
		released: make(chan struct{}),
		status:   make(chan *bldr_plugin.PluginStatusSnapshot, 1),
		restarts: make(chan *bldr_plugin.RestartPluginRequest, 1),
	}
}

// GetPluginInfo returns empty plugin metadata.
func (h *recordingPluginHostServer) GetPluginInfo(
	context.Context,
	*bldr_plugin.GetPluginInfoRequest,
) (*bldr_plugin.GetPluginInfoResponse, error) {
	return &bldr_plugin.GetPluginInfoResponse{}, nil
}

// ExecController rejects the unused controller execution path.
func (h *recordingPluginHostServer) ExecController(
	*controller_exec.ExecControllerRequest,
	bldr_plugin.SRPCPluginHost_ExecControllerStream,
) error {
	return errors.New("ExecController is not used by this test")
}

// LoadPlugin records one plugin load and holds it for its stream lifetime.
func (h *recordingPluginHostServer) LoadPlugin(
	req *bldr_plugin.LoadPluginRequest,
	strm bldr_plugin.SRPCPluginHost_LoadPluginStream,
) error {
	// Publish the recorded plugin load as running for its stream lifetime.
	h.requests <- req.CloneVT()
	if err := strm.Send(&bldr_plugin.LoadPluginResponse{
		PluginStatus: &bldr_plugin.PluginStatus{Running: true},
	}); err != nil {
		return err
	}
	<-strm.Context().Done()
	h.once.Do(func() { close(h.released) })
	return strm.Context().Err()
}

// PluginRpc rejects the unused plugin RPC path.
func (h *recordingPluginHostServer) PluginRpc(bldr_plugin.SRPCPluginHost_PluginRpcStream) error {
	return errors.New("PluginRpc is not used by this test")
}

// PluginFsRpc rejects the unused plugin filesystem RPC path.
func (h *recordingPluginHostServer) PluginFsRpc(bldr_plugin.SRPCPluginHost_PluginFsRpcStream) error {
	return errors.New("PluginFsRpc is not used by this test")
}

// WatchPluginStatus sends each snapshot written to status.
func (h *recordingPluginHostServer) WatchPluginStatus(
	_ *bldr_plugin.WatchPluginStatusRequest,
	strm bldr_plugin.SRPCPluginHost_WatchPluginStatusStream,
) error {
	for {
		select {
		case <-strm.Context().Done():
			return strm.Context().Err()
		case status := <-h.status:
			if err := strm.Send(&bldr_plugin.WatchPluginStatusResponse{Status: status}); err != nil {
				return err
			}
		}
	}
}

// RestartPlugin records the request and finds only the runtime tests' plugin.
func (h *recordingPluginHostServer) RestartPlugin(
	_ context.Context,
	req *bldr_plugin.RestartPluginRequest,
) (*bldr_plugin.RestartPluginResponse, error) {
	h.restarts <- req.CloneVT()
	return &bldr_plugin.RestartPluginResponse{Loaded: req.GetPluginId() == spaceRuntimeManifestID}, nil
}

// ResolveWebEntry rejects the unused web entry path.
func (h *recordingPluginHostServer) ResolveWebEntry(
	context.Context,
	*bldr_plugin.ResolveWebEntryRequest,
) (*bldr_plugin.ResolveWebEntryResponse, error) {
	return nil, errors.New("ResolveWebEntry is not used by this test")
}

// DeleteStorageVolume rejects the unused volume delete.
func (h *recordingPluginHostServer) DeleteStorageVolume(
	context.Context,
	*bldr_plugin.DeleteStorageVolumeRequest,
) (*bldr_plugin.DeleteStorageVolumeResponse, error) {
	return nil, errors.New("DeleteStorageVolume is not used by this test")
}

// _ is a type assertion
var _ bldr_plugin.SRPCPluginHostServer = (*recordingPluginHostServer)(nil)
