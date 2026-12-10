//go:build !js && !wasip1

package localstorage

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
)

// leaseFileName is excluded from read-only Volume discovery because it holds
// only the daemon's runtime state-path lease.
const leaseFileName = "runtime-lock.s4wave"

// Server serves GetLocalStorageMap on the daemon's protected Unix socket,
// refusing to advertise local paths to non-Unix transports such as loopback
// web bridges or remote peers.
type Server struct {
	// stateRoot is the canonical daemon state directory.
	stateRoot string
	// isLocalConn reports whether ctx arrived on a local Unix socket connection.
	isLocalConn func(context.Context) bool
	// hostID identifies this host; defaults to LocalHostID().
	hostID string
}

// NewServer constructs a LocalStorageService server for stateRoot.
func NewServer(stateRoot string, isLocalConn func(context.Context) bool) *Server {
	return &Server{
		stateRoot:   stateRoot,
		isLocalConn: isLocalConn,
		hostID:      LocalHostID(),
	}
}

// GetLocalStorageMap returns the daemon's openable .s4wave Volume paths and
// POSIX device/inode pairs only when ctx came from a verified local Unix socket.
func (s *Server) GetLocalStorageMap(
	ctx context.Context,
	_ *GetLocalStorageMapRequest,
) (*GetLocalStorageMapResponse, error) {
	// Refuse remote and web-bridge callers cleanly with LocalAvailable=false.
	if s.isLocalConn == nil || !s.isLocalConn(ctx) {
		return &GetLocalStorageMapResponse{LocalAvailable: false}, nil
	}

	// Resolve the canonical state root and enumerate regular .s4wave Volume files.
	root, err := filepath.Abs(s.stateRoot)
	if err != nil {
		return &GetLocalStorageMapResponse{LocalAvailable: false}, nil
	}
	if evaluated, evalErr := filepath.EvalSymlinks(root); evalErr == nil {
		root = evaluated
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return &GetLocalStorageMapResponse{
			LocalAvailable: true,
			HostId:         s.hostID,
			StateRoot:      root,
		}, nil
	}

	// Stat each .s4wave file (excluding runtime-lock.s4wave) to attach (dev, ino).
	volumes := make([]*LocalVolumeEntry, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".s4wave") || name == leaseFileName {
			continue
		}
		fullPath := filepath.Join(root, name)
		volumeID := strings.TrimSuffix(name, ".s4wave")
		id, statErr := volume_s4db.StatVolumeIdentity(volumeID, fullPath)
		if statErr != nil {
			continue
		}
		volumes = append(volumes, &LocalVolumeEntry{
			VolumeId: id.VolumeID,
			Path:     id.Path,
			Dev:      id.Dev,
			Ino:      id.Ino,
		})
	}
	sort.Slice(volumes, func(i, j int) bool {
		return volumes[i].GetVolumeId() < volumes[j].GetVolumeId()
	})
	return &GetLocalStorageMapResponse{
		LocalAvailable: true,
		HostId:         s.hostID,
		StateRoot:      root,
		Volumes:        volumes,
	}, nil
}

// _ asserts Server implements SRPCLocalStorageServiceServer.
var _ SRPCLocalStorageServiceServer = (*Server)(nil)
