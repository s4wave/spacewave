package os_sources

import (
	"cmp"
	"strings"
)

// CompareDecimals compares two strings of decimal digits by value, whatever
// their length. An empty string counts as zero.
func CompareDecimals(a, b string) int {
	// Without leading zeros, the longer number is the larger one.
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
}
