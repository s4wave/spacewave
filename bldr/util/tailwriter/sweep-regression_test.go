package tailwriter

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"
)

func TestTailWriterNegativeMaxAndBoundedPartial(t *testing.T) {
	t.Parallel()

	// Negative maxLines must not panic when capturing lines.
	twNeg := New(io.Discard, -1)
	if _, err := twNeg.Write([]byte("a\nb\n")); err != nil {
		t.Fatalf("Write negative max: %v", err)
	}
	if lines := twNeg.Lines(); len(lines) != 0 {
		t.Fatalf("Lines() with negative max = %v, want empty", lines)
	}

	// Unterminated newline-free output must keep partial buffer bounded.
	tw := New(io.Discard, 4)
	if _, err := tw.Write(bytes.Repeat([]byte("z"), 65536*3)); err != nil {
		t.Fatalf("Write long partial: %v", err)
	}
	if len(tw.buf) > 65536 {
		t.Fatalf("partial buffer grew to %d bytes, want <= 65536", len(tw.buf))
	}
}

func BenchmarkTailWriterLinesScale(b *testing.B) {
	for _, n := range []int{100, 1000} {
		// Build a single chunk containing n lines to measure line-scan scaling.
		var sb strings.Builder
		for i := range n {
			sb.WriteString("build-log-line-")
			sb.WriteString(strconv.Itoa(i))
			sb.WriteByte('\n')
		}
		payload := []byte(sb.String())

		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				tw := New(io.Discard, 16)
				if _, err := tw.Write(payload); err != nil {
					b.Fatal(err)
				}
				_ = tw.Lines()
			}
		})
	}
}
