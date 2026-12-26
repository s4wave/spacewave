package os_kconfig_native

import "testing"

func BenchmarkParseAndClampHostGCCVersion(b *testing.B) {
	out := "gcc (Debian 12.2.0-14) 12.2.0\nCopyright (C) 2022 Free Software Foundation, Inc.\n"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got := parseAndClampHostGCCVersion(out, 15)
		if got != "12" {
			b.Fatalf("got %q", got)
		}
	}
}
