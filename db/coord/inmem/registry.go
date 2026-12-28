package inmem

import "sync"

type coordinatorRegistry struct {
	mu       sync.Mutex
	byVolume map[string]*Coordinator
}

var defaultVolumeCoordinators = &coordinatorRegistry{
	byVolume: make(map[string]*Coordinator),
}

// forVolume returns or creates the coordinator stored for volumeID.
func (r *coordinatorRegistry) forVolume(volumeID string) *Coordinator {
	// Serialize lookup and lazy creation for the requested Volume id.
	r.mu.Lock()
	defer r.mu.Unlock()
	coordinator := r.byVolume[volumeID]
	if coordinator == nil {
		coordinator = NewCoordinator()
		r.byVolume[volumeID] = coordinator
	}
	return coordinator
}

// ForVolume returns the process-local coordinator for a Volume id.
func ForVolume(volumeID string) *Coordinator {
	// Give an unnamed Volume its own independent coordinator.
	if volumeID == "" {
		return NewCoordinator()
	}

	// Reuse or register the process-local coordinator for this Volume.
	return defaultVolumeCoordinators.forVolume(volumeID)
}
