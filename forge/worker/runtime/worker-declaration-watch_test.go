//go:build !tinygo && !js

package forge_worker_runtime

import (
	"context"
	"slices"
	"testing"

	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// fixedForgeWorkerSource serves one value.
type fixedForgeWorkerSource struct {
	// value is returned by every wait.
	value *sdk_plugin_host.WatchForgeWorkerResponse
}

// WaitForgeWorker returns the value.
func (s fixedForgeWorkerSource) WaitForgeWorker(context.Context, string, uint64) (*sdk_plugin_host.WatchForgeWorkerResponse, error) {
	return s.value, nil
}

// TestWorkerDeclarationWatchImageSigners checks that the Worker gets the signers
// the Device approves, also while the Device declares no Worker, and refuses a
// value with a signer it cannot decode instead of dropping that signer.
func TestWorkerDeclarationWatchImageSigners(t *testing.T) {
	// Serve a declaration with one approved signer.
	signer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := (&s4wave_device.ForgeWorkerDeclaration{WorkerObjectKey: "worker/a"}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	value := &sdk_plugin_host.WatchForgeWorkerResponse{
		Declaration: data, DeviceObjectKey: "devices/self", Revision: 1, ImageSignerIds: []string{signer.GetPeerID().String()},
	}
	watch := &workerDeclarationWatch{ctx: t.Context(), source: fixedForgeWorkerSource{value: value}}

	// Receive it with and without a declared Worker.
	got, err := watch.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if got.declaration.GetWorkerObjectKey() != "worker/a" || got.deviceKey != "devices/self" || !slices.Equal(got.imageSigners, []peer.ID{signer.GetPeerID()}) {
		t.Fatalf("received %+v", got)
	}
	value.Declaration = nil
	got, err = watch.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if got.declaration != nil || len(got.imageSigners) != 1 {
		t.Fatalf("received %+v without a Worker", got)
	}

	// Refuse a malformed signer.
	value.ImageSignerIds = []string{"not a peer"}
	if _, err := watch.Recv(); err == nil {
		t.Fatal("accepted a malformed signer")
	}
}
