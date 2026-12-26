package resource_unixfs

import "testing"

func BenchmarkMatchGlob(b *testing.B) {
	cases := [][2]string{
		{"src/**/*.ts", "src/components/editor/toolbar/button.ts"},
		{"docs/**/api/*.md", "docs/v2/reference/api/client.md"},
		{"a/**/b/**/c/*.go", "a/x/y/b/z/c/main.go"},
		{"*.json", "package.json"},
		{"src/**/*.css", "src/components/editor/toolbar/button.ts"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, tc := range cases {
			_ = matchGlob(tc[0], tc[1])
		}
	}
}
