package packedmsg

import (
	"strconv"
	"strings"
	"testing"
)

func BenchmarkFindPackedMessagesScale(b *testing.B) {
	encoded := EncodePackedMessage([]byte("spacewave-payload"))
	for _, n := range []int{200, 2000} {
		// Build a log-like string of n base64-like tokens plus one packed message.
		var sb strings.Builder
		for i := range n {
			if i > 0 {
				sb.WriteByte(' ')
			}
			sb.WriteString("ABCDEFGHIJKLMNOP")
		}
		sb.WriteByte(' ')
		sb.WriteString(encoded)
		text := sb.String()

		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				msgs, _ := FindPackedMessages(text)
				if len(msgs) != 1 {
					b.Fatalf("expected 1 packed message, got %d", len(msgs))
				}
			}
		})
	}
}
