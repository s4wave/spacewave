package forge_sandbox

import (
	"io"

	"github.com/s4wave/spacewave/core/frametrack"
)

// AttachSession represents an active terminal or virtual display stream
// attached to a running sandbox.
type AttachSession struct {
	// Kind is the attachment kind that was opened.
	Kind AttachmentKind
	// Stream is the bidirectional attachment stream for terminal attachments.
	Stream io.ReadWriteCloser
	// DisplaySource streams encoded pictures for display attachments.
	DisplaySource frametrack.Source
	// NewDisplayInput binds one refcounted per-viewer input sink for display
	// attachments.
	NewDisplayInput func() frametrack.InputSink
	// ReleaseDisplayInput releases every held key and pointer button on the
	// display attachment (for example on control lease revocation).
	ReleaseDisplayInput func() error
	// CloseAttachment tears down the display attachment without stopping the
	// sandbox or closing its shared persistent GuestBridge mux.
	CloseAttachment func() error
}
