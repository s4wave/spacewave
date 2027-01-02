package scaffold

import (
	"strings"
	"testing"

	"github.com/aperturerobotics/fastjson"
)

// TestStarterFilesQuoteTitle checks that any title reaches app.ts and view.tsx
// as a literal JavaScript reads back unchanged.
func TestStarterFilesQuoteTitle(t *testing.T) {
	for _, title := range []string{"List", `say "hi"`, "bell\x07", "tag\U000e0001", `back\slash`} {
		// Find the literal after each file's title.
		files := StarterFiles("list", title)
		for _, c := range []struct{ file, start, end string }{
			{"app.ts", "  title: ", ",\n"},
			{"view.tsx", "<Page title={", "} lead="},
		} {
			_, rest, ok := strings.Cut(string(files[c.file]), c.start)
			if !ok {
				t.Errorf("%s has no %q", c.file, c.start)
				continue
			}
			literal, _, _ := strings.Cut(rest, c.end)

			// A JSON string is a JavaScript string literal with the same value.
			value, err := fastjson.Parse(literal)
			if err != nil {
				t.Errorf("%s title %s: %v", c.file, literal, err)
				continue
			}
			if got := string(value.GetStringBytes()); got != title {
				t.Errorf("%s title reads as %q, want %q", c.file, got, title)
			}
		}
	}
}
