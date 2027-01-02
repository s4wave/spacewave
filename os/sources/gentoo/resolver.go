package os_sources_gentoo

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// depAtom represents one parsed Gentoo Portage dependency atom (optionally
// versioned, slotted, or a blocker).
type depAtom struct {
	// blocker is true for "!cat/pkg" or "!!cat/pkg" conflict atoms.
	blocker bool
	// op is one of "", ">=", "<=", "=", ">", "<", "~".
	op string
	// catPkg is the "category/package" name without version or slot.
	catPkg string
	// version is the optional PMS version constraint.
	version string
}

// CompareVersion compares two Gentoo PMS version strings (numeric dot
// components, optional letter suffix, _alpha/_beta/_pre/_rc/_p, and -rN).
func CompareVersion(a, b string) int {
	// Compare main version bodies first, then -rN revisions.
	aMain, aRev := splitGentooRevision(a)
	bMain, bRev := splitGentooRevision(b)
	aCore, aSuf := splitGentooSuffixes(aMain)
	bCore, bSuf := splitGentooSuffixes(bMain)
	if c := compareGentooNumbers(aCore, bCore); c != 0 {
		return c
	}
	if c := compareGentooSuffixes(aSuf, bSuf); c != 0 {
		return c
	}
	return cmp.Compare(aRev, bRev)
}

// checkCHOST verifies that a Gentoo CHOST tuple (e.g. "x86_64-pc-linux-gnu" or
// "aarch64-unknown-linux-musl") matches target Arch and UserspaceABI.
func checkCHOST(chost string, wantArch os_sources.Arch, wantABI os_sources.UserspaceABI) error {
	// Extract the leading CPU architecture prefix from CHOST.
	lower := strings.ToLower(strings.TrimSpace(chost))
	if lower == "" {
		return errors.Wrap(os_sources.ErrInvalidPin, "gentoo CHOST pin is required")
	}
	cpu, _, ok := strings.Cut(lower, "-")
	if !ok {
		return errors.Wrapf(os_sources.ErrInvalidPin, "invalid Gentoo CHOST %q", chost)
	}
	normArch, valid := os_sources.NormalizeArch(cpu)
	if !valid || normArch != wantArch {
		return errors.Wrapf(os_sources.ErrArchMismatch, "gentoo CHOST %q arch mismatches target %s", chost, wantArch)
	}

	// Verify libc ABI suffix (-gnu vs -musl) against wantABI.
	detABI := os_sources.ABIGlibc
	if strings.Contains(lower, "musl") {
		detABI = os_sources.ABIMusl
	}
	if wantABI != os_sources.ABIStatic && detABI != wantABI {
		return errors.Wrapf(os_sources.ErrABIMismatch, "gentoo CHOST %q selects %s ABI, want %s", chost, detABI, wantABI)
	}
	return nil
}

// resolveGentooPackages evaluates USE-conditional RDEPEND expressions,
// verifies CHOST/ABI compatibility, rejects blockers, breaks runtime cycles
// deterministically, and returns resolved PackageEntry records in order.
func resolveGentooPackages(
	entries []PackageEntry,
	requested []string,
	useFlags []string,
	wantArch os_sources.Arch,
	wantABI os_sources.UserspaceABI,
) ([]PackageEntry, map[string][]string, error) {
	// Index candidates by category/package (highest version first) checking CHOST.
	if len(requested) == 0 {
		return nil, nil, errors.Wrap(os_sources.ErrInvalidPin, "at least one Gentoo package atom must be requested")
	}
	useSet := make(map[string]struct{}, len(useFlags))
	for _, f := range useFlags {
		f = strings.TrimSpace(f)
		if f != "" {
			useSet[f] = struct{}{}
		}
	}
	byCatPkg := make(map[string][]PackageEntry)
	for _, e := range entries {
		if e.CHOST != "" {
			if err := checkCHOST(e.CHOST, wantArch, wantABI); err != nil {
				continue
			}
		}
		key := e.Category + "/" + e.PN
		byCatPkg[key] = append(byCatPkg[key], e)
	}
	for k := range byCatPkg {
		slices.SortFunc(byCatPkg[k], func(a, b PackageEntry) int {
			if c := CompareVersion(b.Version, a.Version); c != 0 {
				return c
			}
			aUnreq, aMatch := scoreCandidateUSE(a.USE, useSet)
			bUnreq, bMatch := scoreCandidateUSE(b.USE, useSet)
			return cmp.Or(
				cmp.Compare(aUnreq, bUnreq),
				cmp.Compare(bMatch, aMatch),
				cmp.Compare(a.BuildID, b.BuildID),
				cmp.Compare(a.Path, b.Path),
				cmp.Compare(a.CPV, b.CPV),
			)
		})
	}

	// Expand requested atoms transitively evaluating USE-conditional RDEPEND.
	selected := make(map[string]PackageEntry)
	depEdges := make(map[string][]string)
	depSeen := make(map[string]map[string]struct{})
	var blockers []depAtom
	queue := slices.Clone(requested)
	slices.Sort(queue)
	for len(queue) > 0 {
		atomStr := strings.TrimSpace(queue[0])
		queue = queue[1:]
		atom, err := parseDepAtom(atomStr)
		if err != nil {
			return nil, nil, err
		}
		if atom.blocker {
			blockers = append(blockers, atom)
			continue
		}
		if _, done := selected[atom.catPkg]; done {
			continue
		}
		cand, err := selectGentooCandidate(atom, byCatPkg)
		if err != nil {
			return nil, nil, err
		}
		selected[atom.catPkg] = cand

		// Evaluate USE-conditional RDEPEND tokens into active required atoms.
		reqGroups := evalPortageDepend(cand.RDEPEND, useSet)
		for _, grp := range reqGroups {
			depCand, depBlocker, err := resolveDepGroup(grp, selected, byCatPkg)
			if err != nil {
				return nil, nil, errors.Wrapf(err, "package %s", cand.CPV)
			}
			if depBlocker != nil {
				blockers = append(blockers, *depBlocker)
				continue
			}
			depKey := depCand.Category + "/" + depCand.PN
			if depKey == atom.catPkg {
				continue
			}
			if depSeen[atom.catPkg] == nil {
				depSeen[atom.catPkg] = make(map[string]struct{})
			}
			if _, seen := depSeen[atom.catPkg][depKey]; !seen {
				depSeen[atom.catPkg][depKey] = struct{}{}
				depEdges[atom.catPkg] = append(depEdges[atom.catPkg], depKey)
			}
			if _, already := selected[depKey]; !already {
				queue = append(queue, depKey)
			}
		}
	}

	// Fail closed on any active blocker atom matching a selected package.
	for _, blk := range blockers {
		if cur, ok := selected[blk.catPkg]; ok && satisfiesAtomVersion(cur.Version, blk.op, blk.version) {
			return nil, nil, errors.Wrapf(os_sources.ErrPackageConflict, "gentoo blocker !%s conflicts with selected %s", blk.catPkg, cur.CPV)
		}
	}
	return topoSortGentoo(selected, depEdges), depEdges, nil
}

// resolveDepGroup resolves either a single atom or an any-of ("|| ( ... )") group.
func resolveDepGroup(
	grp []string,
	selected map[string]PackageEntry,
	byCatPkg map[string][]PackageEntry,
) (PackageEntry, *depAtom, error) {
	// Prefer an already-selected alternative inside the group first.
	var parsed []depAtom
	for _, raw := range grp {
		a, err := parseDepAtom(raw)
		if err != nil {
			return PackageEntry{}, nil, err
		}
		if a.blocker {
			return PackageEntry{}, &a, nil
		}
		parsed = append(parsed, a)
		if cur, ok := selected[a.catPkg]; ok && satisfiesAtomVersion(cur.Version, a.op, a.version) {
			return cur, nil, nil
		}
	}

	// Otherwise pick the first satisfiable candidate from the group.
	var lastErr error
	for _, a := range parsed {
		cand, err := selectGentooCandidate(a, byCatPkg)
		if err == nil {
			return cand, nil, nil
		}
		lastErr = err
	}
	return PackageEntry{}, nil, lastErr
}

// selectGentooCandidate picks the highest-version binary package satisfying atom.
func selectGentooCandidate(atom depAtom, byCatPkg map[string][]PackageEntry) (PackageEntry, error) {
	// Return the first matching candidate (already sorted descending by version).
	for _, cand := range byCatPkg[atom.catPkg] {
		if satisfiesAtomVersion(cand.Version, atom.op, atom.version) {
			return cand, nil
		}
	}
	return PackageEntry{}, errors.Wrapf(os_sources.ErrUnresolvedDependency, "cannot satisfy Gentoo atom %s%s%s", atom.op, atom.catPkg, atom.version)
}

// evalPortageDepend evaluates Portage USE conditionals ("flag? ( ... )",
// "!flag? ( ... )") and "|| ( ... )" disjunctions into active atom groups.
func evalPortageDepend(expr string, useSet map[string]struct{}) [][]string {
	// Tokenize parenthesized groups while preserving parens inside [...] USE-deps.
	tokens := tokenizePortageDepend(expr)
	var groups [][]string
	idx := 0
	evalDependTokens(tokens, &idx, true, useSet, &groups)
	return groups
}

// tokenizePortageDepend splits a Portage dependency expression into tokens,
// separating top-level "(" and ")" while keeping USE-dependency defaults such
// as "dev-libs/libunistring:0/5=[abi_x86_64(-)]" intact as single tokens.
func tokenizePortageDepend(expr string) []string {
	// Scan runes tracking [...] bracket depth so (-) or (+) inside USE-deps stay attached.
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	bracketDepth := 0
	for i := range len(expr) {
		ch := expr[i]
		switch ch {
		case '[':
			bracketDepth++
			cur.WriteByte(ch)
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
			cur.WriteByte(ch)
		case '(', ')':
			if bracketDepth > 0 {
				cur.WriteByte(ch)
				continue
			}
			flush()
			tokens = append(tokens, string(ch))
		case ' ', '\t', '\n', '\r':
			flush()
		default:
			cur.WriteByte(ch)
		}
	}
	flush()
	return tokens
}

// evalDependTokens recursively evaluates tokenized Portage dependency syntax.
func evalDependTokens(tokens []string, idx *int, active bool, useSet map[string]struct{}, out *[][]string) {
	// Walk tokens until closing paren or end of slice.
	for *idx < len(tokens) {
		tok := tokens[*idx]
		*idx++
		if tok == ")" {
			return
		}
		if tok == "||" && *idx < len(tokens) && tokens[*idx] == "(" {
			*idx++
			alts := evalAnyOfTokens(tokens, idx, active, useSet)
			if active && len(alts) > 0 {
				*out = append(*out, alts)
			}
			continue
		}
		if strings.HasSuffix(tok, "?") && *idx < len(tokens) && tokens[*idx] == "(" {
			*idx++
			cond := evalUSECondition(tok, useSet)
			evalDependTokens(tokens, idx, active && cond, useSet, out)
			continue
		}
		if tok == "(" {
			evalDependTokens(tokens, idx, active, useSet, out)
			continue
		}
		if active {
			*out = append(*out, []string{tok})
		}
	}
}

// evalAnyOfTokens collects active alternative atoms inside a "|| ( ... )" group,
// recursively evaluating nested parentheses, nested "|| ( ... )", and USE
// conditionals while maintaining balanced parenthesis consumption.
func evalAnyOfTokens(tokens []string, idx *int, active bool, useSet map[string]struct{}) []string {
	// Consume tokens until the matching closing paren of this disjunction.
	var alts []string
	for *idx < len(tokens) {
		tok := tokens[*idx]
		*idx++
		if tok == ")" {
			return alts
		}
		if tok == "||" && *idx < len(tokens) && tokens[*idx] == "(" {
			*idx++
			nested := evalAnyOfTokens(tokens, idx, active, useSet)
			if active {
				alts = append(alts, nested...)
			}
			continue
		}
		if strings.HasSuffix(tok, "?") && *idx < len(tokens) && tokens[*idx] == "(" {
			*idx++
			cond := evalUSECondition(tok, useSet)
			var subGroups [][]string
			evalDependTokens(tokens, idx, active && cond, useSet, &subGroups)
			if active && cond {
				for _, g := range subGroups {
					alts = append(alts, g...)
				}
			}
			continue
		}
		if tok == "(" {
			var subGroups [][]string
			evalDependTokens(tokens, idx, active, useSet, &subGroups)
			if active {
				for _, g := range subGroups {
					alts = append(alts, g...)
				}
			}
			continue
		}
		if active {
			alts = append(alts, tok)
		}
	}
	return alts
}

// evalUSECondition evaluates a Portage USE conditional token ("flag?" or "!flag?").
func evalUSECondition(tok string, useSet map[string]struct{}) bool {
	// Parse optional leading negation and check flag membership in useSet.
	flag := strings.TrimSuffix(tok, "?")
	neg := strings.HasPrefix(flag, "!")
	flag = strings.TrimPrefix(flag, "!")
	_, enabled := useSet[flag]
	if neg {
		return !enabled
	}
	return enabled
}

// scoreCandidateUSE counts unrequested USE flags (not in useSet) and matching
// requested USE flags (in useSet) for multi-instance binpkg ranking.
func scoreCandidateUSE(candUSE []string, useSet map[string]struct{}) (int, int) {
	// Tally candidate USE flags against the requested USE flag set.
	unrequested := 0
	matched := 0
	for _, f := range candUSE {
		if _, ok := useSet[f]; ok {
			matched++
		} else {
			unrequested++
		}
	}
	return unrequested, matched
}

// parseDepAtom parses one Gentoo Portage atom such as ">=sys-libs/glibc-2.38:2.2".
func parseDepAtom(raw string) (depAtom, error) {
	// Strip blockers, USE-dep brackets [foo], and :slot suffixes first.
	s := strings.TrimSpace(raw)
	if s == "" {
		return depAtom{}, errors.Wrap(os_sources.ErrInvalidPin, "empty Gentoo atom")
	}
	blocker := false
	for strings.HasPrefix(s, "!") {
		blocker = true
		s = s[1:]
	}
	if bIdx := strings.IndexByte(s, '['); bIdx >= 0 {
		s = s[:bIdx]
	}
	if cIdx := strings.IndexByte(s, ':'); cIdx >= 0 {
		s = s[:cIdx]
	}

	// Extract optional version comparison operator prefix.
	op := ""
	for _, cand := range []string{">=", "<=", "=", ">", "<", "~"} {
		if strings.HasPrefix(s, cand) {
			op = cand
			s = s[len(cand):]
			break
		}
	}
	if op != "" {
		cat, pn, _, ver, err := splitCPV(s)
		if err != nil {
			return depAtom{}, err
		}
		return depAtom{blocker: blocker, op: op, catPkg: cat + "/" + pn, version: ver}, nil
	}
	return depAtom{blocker: blocker, catPkg: s}, nil
}

// satisfiesAtomVersion evaluates Gentoo version comparison operators, including
// trailing "*" version wildcards such as "=sys-libs/glibc-2.41*".
func satisfiesAtomVersion(ver, op, target string) bool {
	// Empty operator accepts any package version.
	if op == "" {
		return true
	}
	if op == "=" && strings.HasSuffix(target, "*") {
		prefix := strings.TrimSuffix(target, "*")
		if !strings.HasPrefix(ver, prefix) {
			return false
		}
		if len(ver) == len(prefix) || strings.HasSuffix(prefix, ".") {
			return true
		}
		next := ver[len(prefix)]
		return next < '0' || next > '9'
	}
	if op == "~" {
		vMain, _ := splitGentooRevision(ver)
		tMain, _ := splitGentooRevision(target)
		return CompareVersion(vMain, tMain) == 0
	}
	c := CompareVersion(ver, target)
	switch op {
	case ">=":
		return c >= 0
	case "<=":
		return c <= 0
	case "=":
		return c == 0
	case ">":
		return c > 0
	case "<":
		return c < 0
	default:
		return false
	}
}

// topoSortGentoo orders selected packages dependencies first, breaking
// legitimate runtime RDEPEND cycles deterministically.
func topoSortGentoo(selected map[string]PackageEntry, depEdges map[string][]string) []PackageEntry {
	// Order by runtime dependencies alone, which never fails on a cycle.
	order, _ := os_sources.OrderDependencies(slices.Collect(maps.Keys(selected)), nil, depEdges)
	ordered := make([]PackageEntry, 0, len(order))
	for _, name := range order {
		ordered = append(ordered, selected[name])
	}
	return ordered
}

// splitGentooRevision splits trailing "-rN" revision suffix.
func splitGentooRevision(v string) (string, int) {
	// Parse integer revision after "-r" when present.
	if idx := strings.LastIndex(v, "-r"); idx >= 0 {
		if r, err := strconv.Atoi(v[idx+2:]); err == nil {
			return v[:idx], r
		}
	}
	return v, 0
}

// splitGentooSuffixes separates dot-version core from _alpha/_rc/_p suffixes.
func splitGentooSuffixes(v string) (string, string) {
	if idx := strings.IndexByte(v, '_'); idx >= 0 {
		return v[:idx], v[idx:]
	}
	return v, ""
}

// compareGentooNumbers compares dotted version numbers with an optional
// trailing letter, such as 1.0.2u, by the rules of PMS section 3.3.
func compareGentooNumbers(a, b string) int {
	// Separate the letter that ends the last component.
	aNum := strings.TrimRight(a, "abcdefghijklmnopqrstuvwxyz")
	bNum := strings.TrimRight(b, "abcdefghijklmnopqrstuvwxyz")
	aParts, bParts := strings.Split(aNum, "."), strings.Split(bNum, ".")

	// Compare the shared components. After the first one, a leading zero makes
	// the component a decimal fraction.
	for i := range min(len(aParts), len(bParts)) {
		c := os_sources.CompareDecimals(aParts[i], bParts[i])
		if i != 0 && (strings.HasPrefix(aParts[i], "0") || strings.HasPrefix(bParts[i], "0")) {
			c = cmp.Compare(strings.TrimRight(aParts[i], "0"), strings.TrimRight(bParts[i], "0"))
		}
		if c != 0 {
			return c
		}
	}

	// A version with more components is newer, and then one with a later letter.
	return cmp.Or(cmp.Compare(len(aParts), len(bParts)), cmp.Compare(a[len(aNum):], b[len(bNum):]))
}

// compareGentooSuffixes compares suffix lists such as _rc2_p1 by the rules of
// PMS section 3.3, where _alpha < _beta < _pre < _rc < no suffix < _p.
func compareGentooSuffixes(a, b string) int {
	// Compare the lists one suffix at a time, class first and then number.
	for a != "" || b != "" {
		var aRank, bRank int
		var aNum, bNum string
		aRank, aNum, a = nextGentooSuffix(a)
		bRank, bNum, b = nextGentooSuffix(b)
		if c := cmp.Or(cmp.Compare(aRank, bRank), os_sources.CompareDecimals(aNum, bNum)); c != 0 {
			return c
		}
	}
	return 0
}

// nextGentooSuffix splits the first suffix off a list and returns its class rank,
// its number and the rest. An empty list yields the rank of a missing suffix.
func nextGentooSuffix(list string) (rank int, number, rest string) {
	// Split the first suffix from the ones that follow it.
	suffix := strings.TrimPrefix(list, "_")
	suffix, after, more := strings.Cut(suffix, "_")
	if more {
		rest = "_" + after
	}

	// Rank the class named before the number.
	class := strings.TrimRight(suffix, "0123456789")
	switch class {
	case "alpha":
		rank = -4
	case "beta":
		rank = -3
	case "pre":
		rank = -2
	case "rc":
		rank = -1
	case "":
		rank = 0
	case "p":
		rank = 1
	default:
		rank = 2
	}
	return rank, suffix[len(class):], rest
}
