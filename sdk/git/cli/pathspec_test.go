//go:build !js

package git_cli

import (
	"strconv"
	"testing"
)

// parseSpec parses path arguments given at a directory of a checkout.
func parseSpec(t testing.TB, prefix string, args ...string) pathspec {
	t.Helper()
	spec, err := (&command{co: &checkout{root: "/repo", prefix: prefix}}).parsePaths(args)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// TestPathspecMatches checks which files and directories a pathspec selects.
func TestPathspecMatches(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prefix  string
		args    []string
		matches []string
		misses  []string
		enters  []string
		skips   []string
	}{
		{name: "empty", matches: []string{"a", "a/b"}, enters: []string{"a"}},
		{name: "top", prefix: "src", args: []string{":/"}, matches: []string{"a", "src/b"}},
		{name: "working directory", prefix: "src", args: []string{"."}, matches: []string{"src/b", "src/c/d"}, misses: []string{"a", "srcs/b"}},
		{
			name: "files and directories", args: []string{"a/b", "dir"},
			matches: []string{"a/b", "a/b/c", "dir/x/y"}, misses: []string{"a", "a/bc", "a/c", "di", "dirs/x"},
			enters: []string{"a", "a/b", "dir/x"}, skips: []string{"b", "dirs"},
		},
		{name: "wildcard", args: []string{"*.go"}, matches: []string{"a.go", "x/y.go", "x.go/z"}, misses: []string{"a.c"}, enters: []string{"x"}},
		{name: "wildcard named as is", args: []string{"[x"}, matches: []string{"[x", "[x/y"}, misses: []string{"x"}},
		{name: "mixed", args: []string{"lib/old.txt", "*.go"}, matches: []string{"lib/old.txt", "b.go"}, misses: []string{"lib/new.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Check the files.
			spec := parseSpec(t, tc.prefix, tc.args...)
			for _, name := range tc.matches {
				if !spec.matches(name) {
					t.Errorf("does not match %q", name)
				}
			}
			for _, name := range tc.misses {
				if spec.matches(name) {
					t.Errorf("matches %q", name)
				}
			}

			// Check the directories a walk enters.
			for _, dir := range tc.enters {
				if !spec.entersDir(dir) {
					t.Errorf("does not enter %q", dir)
				}
			}
			for _, dir := range tc.skips {
				if spec.entersDir(dir) {
					t.Errorf("enters %q", dir)
				}
			}
		})
	}
}

// BenchmarkPathspecMatches tests each of n files against a pathspec that names
// all of them, as after a shell expands a wildcard.
func BenchmarkPathspecMatches(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run("files="+strconv.Itoa(n), func(b *testing.B) {
			// Name the files.
			names := make([]string, n)
			for i := range names {
				names[i] = "src/pkg" + strconv.Itoa(i%50) + "/file" + strconv.Itoa(i) + ".go"
			}
			spec := parseSpec(b, "", names...)

			// Match each of them.
			for b.Loop() {
				for _, name := range names {
					if !spec.matches(name) {
						b.Fatal(name)
					}
				}
			}
		})
	}
}
