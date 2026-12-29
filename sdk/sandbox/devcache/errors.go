package s4wave_sandbox_devcache

import "github.com/pkg/errors"

// ErrOfflineDependencyMissing is returned when an offline sandbox build fails
// because a required Go module or npm/Bun package is absent from the mounted
// devcache volumes.
var ErrOfflineDependencyMissing = errors.New("devcache: offline build missing cached dependency")
