package forge_lib_docker

import (
	"strings"
	"testing"
)

// TestLogTailKeepsEnd checks the tail matches the end of the output through
// writes of any size.
func TestLogTailKeepsEnd(t *testing.T) {
	// Write the output in pieces of each size.
	all := make([]byte, 5*maxLogTail+17)
	for i := range all {
		all[i] = 'a' + byte(i%23)
	}
	for _, size := range []int{4093, 32 << 10, maxLogTail - 1, maxLogTail, 3 * maxLogTail} {
		var tail logTail
		for rest := all; len(rest) != 0; {
			n, err := tail.Write(rest[:min(size, len(rest))])
			if err != nil {
				t.Fatal(err)
			}
			rest = rest[n:]
		}

		// Compare its end.
		_, got, _ := strings.Cut(tail.String(), "\n")
		if got != string(all[len(all)-maxLogTail:]) {
			t.Errorf("writes of %d bytes kept %d bytes that differ from the output's end", size, len(got))
		}
	}
}
