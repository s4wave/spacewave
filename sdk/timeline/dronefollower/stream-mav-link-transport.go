package s4wave_timeline_dronefollower

import (
	"io"
	"sync"
)

// StreamMAVLinkTransport writes MAVLink v2 wire frames to an io.Writer.
type StreamMAVLinkTransport struct {
	mu sync.Mutex
	w  io.Writer
}
