package spacewave_chat_content

import (
	"strings"
	"unicode/utf8"

	"github.com/pkg/errors"
)

// Validate checks the state identity and bounded external JSON object.
func (s *ChatStateChange) Validate() error {
	// Bound the two external identities of the current-state graph label.
	if s.GetType() == "" || !validStateIdentity(s.GetType()) || !validStateIdentity(s.GetStateKey()) {
		return errors.New("chat state requires a bounded type and state key")
	}

	// State payloads stay public and must be complete objects before storage.
	return validateContentJSON("chat state", s.GetContentJson())
}

// validStateIdentity reports whether a state type or key is UTF-8 of at most
// 255 characters without NUL, which separates the two in the graph label.
func validStateIdentity(identity string) bool {
	return utf8.ValidString(identity) && utf8.RuneCountInString(identity) <= 255 && !strings.ContainsRune(identity, 0)
}
