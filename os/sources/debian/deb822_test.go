package os_sources_debian

import (
	"fmt"
	"strings"
	"testing"
)

// TestParseDeb822ReaderContinuations checks how continuation lines join a
// field with and without a value on its first line.
func TestParseDeb822ReaderContinuations(t *testing.T) {
	// Parse two stanzas with multi-line fields and a repeated key.
	stanzas, err := ParseDeb822Reader(strings.NewReader(
		"Package: a\r\nConffiles:\n /etc/a 1\n /etc/b 2\nDescription: short\n long\n\t.\nEmpty:\n\nPackage: b\nPackage: c\n more\n",
	))
	if err != nil {
		t.Fatal(err)
	}

	// Require every field, including an empty one.
	if got, want := fmt.Sprintf("%q", stanzas), fmt.Sprintf("%q", []map[string]string{
		{"package": "a", "conffiles": "/etc/a 1\n/etc/b 2", "description": "short\nlong\n.", "empty": ""},
		{"package": "c\nmore"},
	}); got != want {
		t.Fatalf("stanzas = %s\nwant %s", got, want)
	}
}

// BenchmarkParseDeb822Continuations parses one field of n continuation lines,
// as the file lists of a Release index are.
func BenchmarkParseDeb822Continuations(b *testing.B) {
	for _, n := range []int{5000, 50000} {
		input := "Files:\n" + strings.Repeat(" 0123456789abcdef0123456789abcdef 1234 main/binary-amd64/Packages\n", n)
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			for b.Loop() {
				if _, err := ParseDeb822Reader(strings.NewReader(input)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkTopoSortPackages orders n packages that each depend on two others.
func BenchmarkTopoSortPackages(b *testing.B) {
	for _, n := range []int{500, 5000} {
		selected := make(map[string]PackageEntry, n)
		edges := make(map[string][]string, n)
		for i := range n {
			name := fmt.Sprintf("pkg-%05d", i)
			selected[name] = PackageEntry{}
			if i > 1 {
				edges[name] = []string{fmt.Sprintf("pkg-%05d", i/2), fmt.Sprintf("pkg-%05d", i-1)}
			}
		}
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			for b.Loop() {
				if _, err := topoSortPackages(selected, nil, edges); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
