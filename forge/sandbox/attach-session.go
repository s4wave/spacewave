package forge_sandbox

import (
	"io"

	"github.com/aperturerobotics/starpc/srpc"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
)

// AttachSession represents an active terminal, virtual display or command
// attachment to a running sandbox.
type AttachSession struct {
	// Kind is the attachment kind that was opened.
	Kind AttachmentKind
	// Stream is the bidirectional attachment stream for terminal attachments.
	Stream io.ReadWriteCloser
	// Commands serves the sandbox's supervised commands when Kind is
	// ATTACHMENT_KIND_COMMAND. It shares the runtime's guest connection: a call
	// fails once that connection ended, and a new Attach reaches the same
	// commands over a new connection.
	Commands sandbox_command.SRPCCommandServiceClient

	// GuestClient calls the services the guest serves when Kind is
	// ATTACHMENT_KIND_GUEST_BRIDGE. It shares the sandbox's connection, so the
	// holder must not close anything.
	GuestClient srpc.Client
	// DisplaySession is the underlying virtual display session when Kind is
	// ATTACHMENT_KIND_DISPLAY, suitable for media/display SessionRegistry lookup.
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
