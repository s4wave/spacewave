package forge_sandbox

import (
	"io"

	display_virtual "github.com/s4wave/spacewave/core/display/virtual"
	"github.com/s4wave/spacewave/core/frametrack"
)

// AttachSession represents an active terminal or virtual display stream
// attached to a running sandbox.
type AttachSession struct {
	// Kind is the attachment kind that was opened.
	Kind AttachmentKind
	// Stream is the bidirectional attachment stream for terminal attachments.
	Stream io.ReadWriteCloser
	// DisplaySession is the underlying virtual display session when Kind is
	// ATTACHMENT_KIND_DISPLAY, suitable for core/display SessionRegistry lookup.
	DisplaySession *display_virtual.Session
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
