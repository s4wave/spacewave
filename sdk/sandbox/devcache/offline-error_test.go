package s4wave_sandbox_devcache

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestClassifyOfflineErrorKeepsUTF8 checks a long diagnostic is cut between
// characters, since the error is stored in a protobuf string.
func TestClassifyOfflineErrorKeepsUTF8(t *testing.T) {
	for pad := range 3 {
		line := strings.Repeat("x", pad) + strings.Repeat("☃", maxOfflineDetailBytes) + " GOPROXY=off"
		err := ClassifyOfflineError("go: module lookup disabled by GOPROXY=off "+line, "")
		if err == nil || !utf8.ValidString(err.Error()) {
			t.Errorf("pad %d: error %q is not valid UTF-8", pad, err)
		}
	}
}
