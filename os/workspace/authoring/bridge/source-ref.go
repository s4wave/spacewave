package os_workspace_authoring_bridge

import (
	"strings"

	"github.com/pkg/errors"
)

// SourceRef identifies a Space World Repo or UnixFS object key and its
// required immutable revision pin.
type SourceRef struct {
	// ObjectKey is the Space World object key (never a host filesystem path).
	ObjectKey string
	// Pin is the immutable 40-char Git commit SHA or UnixFS root ref pin.
	Pin string
}

// ValidateWorldObjectKey checks that key is a clean Space World object key and
// never a host filesystem path, URI, home shortcut, or traversal sequence.
func ValidateWorldObjectKey(raw string) (string, error) {
	// Reject empty keys, host paths, URIs, and traversal segments up front.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.Wrap(ErrHostPathDenied, "empty source key")
	}
	if strings.ContainsRune(trimmed, '\x00') || strings.ContainsRune(trimmed, '\\') {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "~") || strings.HasPrefix(trimmed, ".") {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}
	if strings.Contains(trimmed, "://") || strings.HasPrefix(strings.ToLower(trimmed), "file:") {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}
	if len(trimmed) >= 2 && isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}
	if strings.HasSuffix(trimmed, "/") {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}

	// Ensure every slash-separated segment is non-empty and not a dot traversal.
	for seg := range strings.SplitSeq(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
		}
	}
	return trimmed, nil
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
	key, err := ValidateWorldObjectKey(keyPart)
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
	if !isCleanPinToken(pinPart) {
		return SourceRef{}, errors.Wrapf(ErrSourcePinMismatch, "malformed source pin %q for %q", pinPart, key)
	}
	return SourceRef{ObjectKey: key, Pin: pinPart}, nil
}

// isCleanPinToken reports whether s is a non-empty pin token free of
// whitespace, control characters, path separators, and ref delimiters.
func isCleanPinToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if b <= 0x20 || b >= 0x7f || b == '/' || b == '\\' || b == '@' {
			return false
		}
	}
	return true
}

// isHexDigestPin reports whether s is an even-length hexadecimal hash digest
// of at least 32 hex characters (128 bits).
func isHexDigestPin(s string) bool {
	if len(s) < 32 || len(s)%2 != 0 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// isASCIIAlpha reports whether b is an ASCII letter.
func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
