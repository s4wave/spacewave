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
	return protocol.ID("alpha/sandbox/command/1/" + hashSandbox(spaceID, objectKey))
}

// hashSandbox returns a name unique to one sandbox of one Space. It hashes each
// part first, so the two never run into each other.
func hashSandbox(spaceID, objectKey string) string {
	space, object := sha256.Sum256([]byte(spaceID)), sha256.Sum256([]byte(objectKey))
	sum := sha256.Sum256(append(space[:], object[:]...))
	return hex.EncodeToString(sum[:])
}
