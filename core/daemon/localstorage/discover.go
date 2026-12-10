//go:build !js && !wasip1

package localstorage

import (
	"context"

	"github.com/aperturerobotics/starpc/srpc"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
)

// Discover queries the daemon over rpcClient for same-machine read-only s4db
// Volume identities. Non-local targets, mismatched host fingerprints, or files
// whose on-disk (dev, ino) disagrees with the daemon are excluded cleanly so
// callers fall back to SRPC.
func Discover(
	ctx context.Context,
	rpcClient srpc.Client,
	isUnixTarget bool,
) ([]volume_s4db.VolumeIdentity, string) {
	// Never attempt local disk discovery on SSH, QUIC, or web targets.
	if !isUnixTarget || rpcClient == nil {
		return nil, ""
	}

	// Query the daemon's LocalStorageService and require same-host verification.
	svc := NewSRPCLocalStorageServiceClient(rpcClient)
	resp, err := svc.GetLocalStorageMap(ctx, &GetLocalStorageMapRequest{})
	if err != nil || !resp.GetLocalAvailable() {
		return nil, ""
	}
	if resp.GetHostId() == "" || resp.GetHostId() != LocalHostID() {
		return nil, ""
	}

	// Verify each advertised .s4wave file resolves to the exact same local inode.
	verified := make([]volume_s4db.VolumeIdentity, 0, len(resp.GetVolumes()))
	for _, entry := range resp.GetVolumes() {
		expected := volume_s4db.VolumeIdentity{
			VolumeID: entry.GetVolumeId(),
			Path:     entry.GetPath(),
			Dev:      entry.GetDev(),
			Ino:      entry.GetIno(),
		}
		actual, statErr := volume_s4db.StatVolumeIdentity(expected.VolumeID, expected.Path)
		if statErr != nil || !actual.MatchesIdentity(expected) {
			continue
		}
		verified = append(verified, actual)
	}
	return verified, resp.GetStateRoot()
}
