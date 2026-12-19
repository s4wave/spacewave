package os_sources_debian

import (
	"cmp"
	"strconv"
	"strings"
)

// CompareVersion compares two Debian package versions according to Debian
// Policy section 5.6.12 ([epoch:]upstream_version[-debian_revision]).
func CompareVersion(a, b string) int {
	// Compare numeric epochs first, defaulting to 0 when omitted.
	aEpoch, aUp, aRev := splitDebianVersion(a)
	bEpoch, bUp, bRev := splitDebianVersion(b)
	if c := cmp.Compare(aEpoch, bEpoch); c != 0 {
		return c
	}

	// Compare upstream versions, then optional Debian revisions.
	if c := compareVersionPart(aUp, bUp); c != 0 {
		return c
	}
	return compareVersionPart(aRev, bRev)
}

// SatisfiesConstraint checks whether version ver satisfies a Debian dependency
// operator ("<<", "<=", "=", ">=", ">>") against target.
func SatisfiesConstraint(ver, op, target string) bool {
	// Empty operator accepts any installed version.
	if op == "" {
		return true
	}
	c := CompareVersion(ver, target)
	switch op {
	case "<<", "<":
		return c < 0
	case "<=":
		return c <= 0
	case "=":
		return c == 0
	case ">=":
		return c >= 0
	case ">>", ">":
		return c > 0
	default:
		return false
	}
}

// splitDebianVersion decomposes [epoch:]upstream[-revision].
func splitDebianVersion(v string) (int, string, string) {
	// Parse optional epoch prefix before the first colon.
	v = strings.TrimSpace(v)
	epoch := 0
	if eStr, rest, ok := strings.Cut(v, ":"); ok {
		if parsed, err := strconv.Atoi(eStr); err == nil {
			epoch = parsed
			v = rest
		}
	}

	// Split upstream and revision at the last hyphen.
	if idx := strings.LastIndexByte(v, '-'); idx >= 0 {
		return epoch, v[:idx], v[idx+1:]
	}
	return epoch, v, ""
}

// compareVersionPart compares Debian upstream or revision strings using
// alternating non-digit lexical and numeric segments with '~' sorting lowest.
func compareVersionPart(a, b string) int {
	// Walk both strings comparing non-digit and digit runs alternately.
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		// Compare leading non-digit segments character-by-character.
		for (i < len(a) && !isDigit(a[i])) || (j < len(b) && !isDigit(b[j])) {
			ac := 0
			if i < len(a) && !isDigit(a[i]) {
				ac = dpkgCharOrder(a[i])
				i++
			}
			bc := 0
			if j < len(b) && !isDigit(b[j]) {
				bc = dpkgCharOrder(b[j])
				j++
			}
			if ac != bc {
				return cmp.Compare(ac, bc)
			}
		}

		// Compare leading numeric segments by value, ignoring leading zeros.
		if c := compareNumericRun(a, b, &i, &j); c != 0 {
			return c
		}
	}
	return 0
}

// compareNumericRun advances i and j over decimal digit runs and compares
// their integer values without overflow.
func compareNumericRun(a, b string, i, j *int) int {
	// Skip leading zeros in both digit runs.
	for *i < len(a) && a[*i] == '0' {
		*i++
	}
	for *j < len(b) && b[*j] == '0' {
		*j++
	}

	// Compare digit lengths first, then first differing digit.
	firstDiff := 0
	for *i < len(a) && isDigit(a[*i]) && *j < len(b) && isDigit(b[*j]) {
		if firstDiff == 0 && a[*i] != b[*j] {
			firstDiff = cmp.Compare(a[*i], b[*j])
		}
		*i++
		*j++
	}
	if *i < len(a) && isDigit(a[*i]) {
		return 1
	}
	if *j < len(b) && isDigit(b[*j]) {
		return -1
	}
	return firstDiff
}

// dpkgCharOrder assigns Debian's sort weight: '~' < end-of-string (0) < letters
// < other non-digit characters.
func dpkgCharOrder(c byte) int {
	if c == '~' {
		return -1
	}
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
		return int(c)
	}
	return int(c) + 256
}

// isDigit reports whether c is an ASCII decimal digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}
