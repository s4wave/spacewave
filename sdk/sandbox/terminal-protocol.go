package s4wave_sandbox

import (
	"strings"

	"github.com/s4wave/spacewave/net/protocol"
)

// MaxTerminalFrameSize bounds one serialized TerminalFrame packet on a sandbox
// terminal Bifrost stream.
const MaxTerminalFrameSize = 1 << 20

// TerminalProtocolID returns the Bifrost stream protocol ID for on-demand
// terminal attachments to the sandbox at objectKey.
func TerminalProtocolID(objectKey string) protocol.ID {
	// Sanitize objectKey into a safe single-segment protocol suffix.
	var b strings.Builder
	for _, r := range objectKey {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "sandbox"
	}
	return protocol.ID("alpha/sandbox/terminal/1/" + base)
}
