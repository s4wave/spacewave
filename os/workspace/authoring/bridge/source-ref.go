package os_workspace_authoring_bridge

import (
	"strings"

	"github.com/pkg/errors"
	os_space "github.com/s4wave/spacewave/os/space"
)

// SourceRef identifies a Space World Repo or UnixFS object key and its
// required immutable revision pin.
type SourceRef struct {
	// ObjectKey is the Space World object key (never a host filesystem path).
	ObjectKey string
	// Pin is the immutable 40-char Git commit SHA or UnixFS root ref pin.
	Pin string
}

// ParseSourceRef parses "<world-object-key>@<pin>" (or "<world-object-key>"
// when fallbackPin supplies the saved workspace pin) and rejects host paths
// and unpinned references.
func ParseSourceRef(raw string, fallbackPin string) (SourceRef, error) {
	// Split an optional @pin suffix and validate the Space World object key.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return SourceRef{}, errors.Wrap(ErrHostPathDenied, "empty source reference")
	}
	keyPart := trimmed
	pinPart := ""
	if idx := strings.LastIndex(trimmed, "@"); idx >= 0 {
		keyPart = trimmed[:idx]
		pinPart = strings.TrimSpace(trimmed[idx+1:])
	}
	key, err := os_space.ValidateObjectKey(keyPart)
	if err != nil {
		return SourceRef{}, err
	}

	// Fall back to the saved workspace pin when omitted and reject unpinned or malformed sources.
	if pinPart == "" {
		pinPart = strings.TrimSpace(fallbackPin)
	}
	if pinPart == "" {
		return SourceRef{}, errors.Wrapf(ErrUnpinnedSource, "source %q", key)
	}
	if !os_space.IsCleanPin(pinPart) {
		return SourceRef{}, errors.Wrapf(ErrSourcePinMismatch, "malformed source pin %q for %q", pinPart, key)
	}
	return SourceRef{ObjectKey: key, Pin: pinPart}, nil
}
