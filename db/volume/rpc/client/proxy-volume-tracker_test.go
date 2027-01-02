package volume_rpc_client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/db/volume"
	volume_rpc "github.com/s4wave/spacewave/db/volume/rpc"
	"github.com/s4wave/spacewave/net/peer"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// scriptedVolumes reports the volume info a test sets.
type scriptedVolumes struct {
	info *ccontainer.CContainer[*volume_rpc.WatchVolumeInfoResponse]
}

// WatchVolumeInfo sends the current info and each change, as the real service
// does, so a client that watches again misses nothing.
func (s *scriptedVolumes) WatchVolumeInfo(_ *volume_rpc.WatchVolumeInfoRequest, strm volume_rpc.SRPCAccessVolumes_WatchVolumeInfoStream) error {
	var sent *volume_rpc.WatchVolumeInfoResponse
	for {
		info, err := s.info.WaitValueChange(strm.Context(), sent, nil)
		if err != nil {
			return err
		}
		if err := strm.Send(info); err != nil {
			return err
		}
		sent = info
	}
}

// VolumeRpc refuses volume calls: the tests read only the volume info.
func (s *scriptedVolumes) VolumeRpc(volume_rpc.SRPCAccessVolumes_VolumeRpcStream) error {
	return errors.New("no volume calls")
}

// TestProxyVolumeFollowsRemoteVolume checks that a proxy volume is offered only
// while the remote reports one, and is offered again when the remote returns.
func TestProxyVolumeFollowsRemoteVolume(t *testing.T) {
	// Serve scripted volume info.
	const serviceID, volumeID = "test.AccessVolumes", "remote-volume"
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	remote := &scriptedVolumes{info: ccontainer.NewCContainer[*volume_rpc.WatchVolumeInfoResponse](nil)}
	mux := srpc.NewMux()
	if err := mux.Register(volume_rpc.NewSRPCAccessVolumesHandler(remote, serviceID)); err != nil {
		t.Fatal(err)
	}

	// Offer the service to a bus and run the client controller on it.
	b, sr, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	sr.AddFactory(NewFactory(b))
	rpcCtrl := bifrost_rpc.NewClientController(
		le, b,
		controller.NewInfo("test/rpc", controller.MustParseVersion("0.0.1"), "test rpc client"),
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))),
		nil,
	)
	rpcRel, err := b.AddController(ctx, rpcCtrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rpcRel()
	ctrl, err := NewController(le, b, NewConfig(serviceID, volumeID))
	if err != nil {
		t.Fatal(err)
	}
	ctrlRel, err := b.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrlRel()

	// Describe the remote volume by a real peer, which a proxy needs to run.
	ref, tracker, _ := ctrl.proxyVolumes.AddKeyRef(volumeID)
	defer ref.Release()
	volPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	info := &volume.VolumeInfo{
		VolumeId:       volumeID,
		PeerId:         volPeer.GetPeerID().String(),
		ControllerInfo: controller.NewInfo("test/remote", controller.MustParseVersion("0.0.1"), "remote volume"),
	}

	// Report the volume, drop it, and report it again.
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for range 3 {
		remote.info.SetValue(&volume_rpc.WatchVolumeInfoResponse{VolumeInfo: info})
		offered, err := tracker.proxyVolCtr.WaitValue(waitCtx, nil)
		if err != nil {
			t.Fatalf("no proxy of a reported volume: %v", err)
		}
		if got := offered.volumeInfo.GetVolumeId(); got != volumeID {
			t.Fatalf("offered a proxy of volume %q, want %q", got, volumeID)
		}
		remote.info.SetValue(&volume_rpc.WatchVolumeInfoResponse{NotFound: true})
		next, err := tracker.proxyVolCtr.WaitValueChange(waitCtx, offered, nil)
		if err != nil {
			t.Fatalf("the proxy of a lost volume stayed: %v", err)
		}
		if next != nil {
			t.Fatalf("offered a proxy of volume %q after the remote lost it", next.volumeInfo.GetVolumeId())
		}
	}
}
