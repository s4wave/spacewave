package forge_sandbox

import "io"

// AttachSession represents an active terminal or display stream attached to a
// running sandbox.
type AttachSession struct {
	// Kind is the attachment kind that was opened.
	Kind AttachmentKind
	// Stream is the bidirectional attachment stream.
	Stream io.ReadWriteCloser
}
