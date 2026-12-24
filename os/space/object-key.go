package os_space

import (
	"strings"

	"github.com/pkg/errors"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// ValidateObjectKey trims raw and returns it when it is a clean Space World
// object key. A host filesystem path, URI, home shortcut, Windows drive,
// control character or dot traversal returns ErrHostPathDenied.
func ValidateObjectKey(raw string) (string, error) {
	// Report every malformed key as ErrHostPathDenied so callers fail closed on one error.
	key := strings.TrimSpace(raw)
	if err := os_workspace.ValidateSpaceWorldKey(key); err != nil {
		return "", errors.Wrap(ErrHostPathDenied, err.Error())
	}
	return key, nil
}
