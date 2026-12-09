package virtual

// PacerState summarizes the closed-loop H.264 bitrate and FPS pacing state.
type PacerState struct {
	// TargetBitrateKbps is the current adaptive H.264 bitrate in kbps.
	TargetBitrateKbps uint32
	// TargetFPS is the current adaptive frame rate cap.
	TargetFPS uint32
	// InFlightFrames is the count of sent frames not yet acknowledged by the viewer.
	InFlightFrames uint64
	// LastViewerWaitUs is the most recently reported viewer queue delay in microseconds.
	LastViewerWaitUs uint32
	// TotalAcks counts all FrameAck messages received from the viewer.
	TotalAcks uint64
	// DroppedAcks counts frames the viewer reported superseding before draw.
	DroppedAcks uint64
}
