package s4wave_sandbox

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/s4wave/spacewave/net/protocol"
)

// CommandProtocolID returns the Bifrost stream protocol ID for commands in the
// sandbox at objectKey of the Space spaceID. It hashes both, so two sandboxes on
// one Device never share a protocol, whatever characters their keys use.
func CommandProtocolID(spaceID, objectKey string) protocol.ID {
	space, object := sha256.Sum256([]byte(spaceID)), sha256.Sum256([]byte(objectKey))
	sum := sha256.Sum256(append(space[:], object[:]...))
	return protocol.ID("alpha/sandbox/command/1/" + hex.EncodeToString(sum[:]))
}
