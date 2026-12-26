package git_cli

import "testing"

func BenchmarkSplitMessage(b *testing.B) {
	b.Run("singleLine", func(b *testing.B) {
		msg := "feat: add fast path for commit messages\n\nBody paragraph here.\n"
		b.ReportAllocs()
		for b.Loop() {
			subj, body := splitMessage(msg)
			if subj == "" || body == "" {
				b.Fatalf("subj=%q body=%q", subj, body)
			}
		}
	})
	b.Run("multiLine", func(b *testing.B) {
		msg := "feat: add fast path\nfor wrapped subjects\n\nBody paragraph here.\n"
		b.ReportAllocs()
		for b.Loop() {
			subj, body := splitMessage(msg)
			if subj == "" || body == "" {
				b.Fatalf("subj=%q body=%q", subj, body)
			}
		}
	})
}
