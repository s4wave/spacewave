package os_sources_arch

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// CompareVersion compares two Arch Linux ALPM package versions following
// libalpm's vercmp rules ([epoch:]pkgver[-pkgrel]).
func CompareVersion(a, b string) int {
	// Compare numeric epochs first, defaulting to 0 when absent.
	aEp, aVer, aRel := splitALPMVersion(a)
	bEp, bVer, bRel := splitALPMVersion(b)
	if c := cmp.Compare(aEp, bEp); c != 0 {
		return c
	}
	if c := compareALPMPart(aVer, bVer); c != 0 {
		return c
	}

	// A version without a release, as a dependency may give, matches every one.
	if aRel == "" || bRel == "" {
		return 0
	}
	return compareALPMPart(aRel, bRel)
}

// archProvider binds a target-compatible package to one declared %PROVIDES%
// version (empty when the virtual capability is unversioned).
type archProvider struct {
	// entry is the target-compatible package providing the capability.
	entry PackageEntry
	// providedVer is the optional version from %PROVIDES% (e.g. "8-64").
	providedVer string
}

// resolveTransaction resolves a single coherent, atomic Arch pacman
// transaction checking architecture, dependencies, providers, conflicts, and
// cycles, returning packages in deterministic topological install order.
func resolveTransaction(
	entries []PackageEntry,
	requested []string,
	targetArch string,
) ([]PackageEntry, map[string][]string, error) {
	// Index target-compatible packages (targetArch or "any") and virtual providers.
	if len(requested) == 0 {
		return nil, nil, errors.Wrap(os_sources.ErrInvalidPin, "at least one Arch package must be requested")
	}
	byName, providers, foreignArch := indexArchCandidates(entries, targetArch)

	// Expand requested packages transitively through %DEPENDS% and %PROVIDES%.
	selected := make(map[string]PackageEntry)
	depEdges := make(map[string][]string)
	depSeen := make(map[string]map[string]struct{})
	queue := slices.Clone(requested)
	slices.Sort(queue)
	for len(queue) > 0 {
		req := strings.TrimSpace(queue[0])
		queue = queue[1:]
		name, op, ver := parseArchDep(req)
		if name == "" {
			continue
		}
		if _, done := selected[name]; done {
			continue
		}
		cand, err := pickArchCandidate(name, op, ver, selected, byName, providers, foreignArch)
		if err != nil {
			return nil, nil, err
		}
		if _, done := selected[cand.Name]; done {
			continue
		}
		selected[cand.Name] = cand

		// Resolve every %DEPENDS% constraint of cand.
		for _, depExpr := range cand.Depends {
			dName, dOp, dVer := parseArchDep(depExpr)
			depCand, err := pickArchCandidate(dName, dOp, dVer, selected, byName, providers, foreignArch)
			if err != nil {
				return nil, nil, errors.Wrapf(err, "package %s (%s)", cand.Name, cand.Version)
			}
			if depCand.Name == cand.Name {
				continue
			}
			if depSeen[cand.Name] == nil {
				depSeen[cand.Name] = make(map[string]struct{})
			}
			if _, exists := depSeen[cand.Name][depCand.Name]; !exists {
				depSeen[cand.Name][depCand.Name] = struct{}{}
				depEdges[cand.Name] = append(depEdges[cand.Name], depCand.Name)
			}
			if _, already := selected[depCand.Name]; !already {
				queue = append(queue, depCand.Name)
			}
		}
	}

	// Enforce %CONFLICTS% across the coherent transaction and sort topologically.
	if err := checkArchConflicts(selected); err != nil {
		return nil, nil, err
	}
	return topoSortArch(selected, depEdges), depEdges, nil
}

// indexArchCandidates builds target-compatible and foreign-arch lookup tables.
func indexArchCandidates(entries []PackageEntry, targetArch string) (map[string][]PackageEntry, map[string][]archProvider, map[string]string) {
	// Partition sync DB entries into target-compatible vs foreign-arch maps.
	byName := make(map[string][]PackageEntry)
	providers := make(map[string][]archProvider)
	foreignArch := make(map[string]string)
	for _, e := range entries {
		if e.Arch != targetArch && e.Arch != "any" {
			foreignArch[e.Name] = e.Arch
			continue
		}
		byName[e.Name] = append(byName[e.Name], e)
		for _, prov := range e.Provides {
			pName, _, pVer := parseArchDep(prov)
			if pName != "" {
				providers[pName] = append(providers[pName], archProvider{entry: e, providedVer: pVer})
			}
		}
	}

	// Sort candidate lists descending by ALPM version.
	for k := range byName {
		slices.SortFunc(byName[k], func(a, b PackageEntry) int {
			return cmp.Or(CompareVersion(b.Version, a.Version), cmp.Compare(a.Name, b.Name))
		})
	}
	for k := range providers {
		slices.SortFunc(providers[k], func(a, b archProvider) int {
			return cmp.Or(
				CompareVersion(b.entry.Version, a.entry.Version),
				cmp.Compare(a.entry.Name, b.entry.Name),
				CompareVersion(b.providedVer, a.providedVer),
			)
		})
	}
	return byName, providers, foreignArch
}

// pickArchCandidate finds the highest-version concrete or virtual provider,
// preferring packages already selected in the current transaction.
func pickArchCandidate(
	name, op, ver string,
	selected map[string]PackageEntry,
	byName map[string][]PackageEntry,
	providers map[string][]archProvider,
	foreignArch map[string]string,
) (PackageEntry, error) {
	// Prefer already-selected packages matching by name or virtual %PROVIDES%.
	if sel, ok := selected[name]; ok && satisfiesArchConstraint(sel.Version, op, ver) {
		return sel, nil
	}
	for _, p := range providers[name] {
		if sel, ok := selected[p.entry.Name]; ok && sel.Version == p.entry.Version && satisfiesArchProvider(p, op, ver) {
			return sel, nil
		}
	}

	// Search concrete packages, then virtual %PROVIDES%, then foreign-arch errors.
	for _, c := range byName[name] {
		if satisfiesArchConstraint(c.Version, op, ver) {
			return c, nil
		}
	}
	for _, p := range providers[name] {
		if satisfiesArchProvider(p, op, ver) {
			return p.entry, nil
		}
	}
	if badArch, isForeign := foreignArch[name]; isForeign {
		return PackageEntry{}, errors.Wrapf(os_sources.ErrArchMismatch, "arch package %q only available for foreign arch %q", name, badArch)
	}
	return PackageEntry{}, errors.Wrapf(os_sources.ErrUnresolvedDependency, "cannot satisfy arch dependency %s%s%s", name, op, ver)
}

// satisfiesArchProvider checks a version constraint against a virtual provider,
// preferring the declared %PROVIDES% version and falling back to entry.Version.
func satisfiesArchProvider(p archProvider, op, ver string) bool {
	if op == "" {
		return true
	}
	candVer := p.providedVer
	if candVer == "" {
		candVer = p.entry.Version
	}
	return satisfiesArchConstraint(candVer, op, ver)
}

// checkArchConflicts rejects any %CONFLICTS% pair inside selected.
func checkArchConflicts(selected map[string]PackageEntry) error {
	// Check every selected package's %CONFLICTS% list against all other selections.
	for _, pkg := range selected {
		for _, raw := range pkg.Conflicts {
			cName, cOp, cVer := parseArchDep(raw)
			other, ok := selected[cName]
			if !ok || other.Name == pkg.Name {
				continue
			}
			if satisfiesArchConstraint(other.Version, cOp, cVer) {
				return errors.Wrapf(os_sources.ErrPackageConflict, "arch package %s conflicts with %s", pkg.Name, other.Name)
			}
		}
	}
	return nil
}

// topoSortArch orders selected packages dependencies first, breaking Arch
// runtime dependency cycles deterministically.
func topoSortArch(selected map[string]PackageEntry, depEdges map[string][]string) []PackageEntry {
	// Order by runtime dependencies alone, which never fails on a cycle.
	order, _ := os_sources.OrderDependencies(slices.Collect(maps.Keys(selected)), nil, depEdges)
	ordered := make([]PackageEntry, 0, len(order))
	for _, name := range order {
		ordered = append(ordered, selected[name])
	}
	return ordered
}

// parseArchDep parses "name>=1.2-1", "name=2.0", or bare "name".
func parseArchDep(expr string) (string, string, string) {
	// Match multi-character operators before single-character operators.
	s := strings.TrimSpace(expr)
	for _, op := range []string{">=", "<=", "=", ">", "<"} {
		if before, after, ok := strings.Cut(s, op); ok {
			return strings.TrimSpace(before), op, strings.TrimSpace(after)
		}
	}
	return s, "", ""
}

// satisfiesArchConstraint checks ALPM version constraints.
func satisfiesArchConstraint(ver, op, target string) bool {
	if op == "" {
		return true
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

// splitALPMVersion splits [epoch:]pkgver[-pkgrel].
func splitALPMVersion(v string) (int, string, string) {
	// Parse optional epoch prefix before ':'.
	v = strings.TrimSpace(v)
	epoch := 0
	if eStr, rest, ok := strings.Cut(v, ":"); ok {
		if parsed, err := strconv.Atoi(eStr); err == nil {
			epoch = parsed
			v = rest
		}
	}
	if idx := strings.LastIndexByte(v, '-'); idx >= 0 {
		return epoch, v[:idx], v[idx+1:]
	}
	return epoch, v, ""
}

// compareALPMPart compares one version or release string as libalpm's
// rpmvercmp does, by alternating numeric and alphabetic segments.
func compareALPMPart(a, b string) int {
	// Compare segments until one string runs out.
	for a != "" && b != "" {
		// Skip the separators, where a longer run is the newer version.
		aRest := strings.TrimLeftFunc(a, isALPMSeparator)
		bRest := strings.TrimLeftFunc(b, isALPMSeparator)
		if aRest == "" || bRest == "" {
			a, b = aRest, bRest
			break
		}
		if c := cmp.Compare(len(a)-len(aRest), len(b)-len(bRest)); c != 0 {
			return c
		}

		// Compare the next segments, where a number is newer than letters.
		aNum, bNum := isDigit(aRest[0]), isDigit(bRest[0])
		if aNum != bNum {
			if aNum {
				return 1
			}
			return -1
		}
		aSeg := alpmSegment(aRest, aNum)
		bSeg := alpmSegment(bRest, bNum)
		c := cmp.Compare(aSeg, bSeg)
		if aNum {
			c = os_sources.CompareDecimals(aSeg, bSeg)
		}
		if c != 0 {
			return c
		}
		a, b = aRest[len(aSeg):], bRest[len(bSeg):]
	}

	// A remaining letter marks a pre-release, such as 1.0rc1, older than the
	// version without it. Any other remainder is newer.
	switch {
	case a == "" && b == "":
		return 0
	case a == "" && !isAlpha(b[0]), a != "" && isAlpha(a[0]):
		return -1
	default:
		return 1
	}
}

// alpmSegment returns the leading run of digits or of letters in s.
func alpmSegment(s string, digits bool) string {
	end := 0
	for end < len(s) && isAlnum(s[end]) && isDigit(s[end]) == digits {
		end++
	}
	return s[:end]
}

// isALPMSeparator reports whether r separates version segments.
func isALPMSeparator(r rune) bool {
	return r >= 0x80 || !isAlnum(byte(r)) //nolint:gosec // the first test leaves only ASCII runes.
}

// isAlpha reports whether c is an ASCII letter.
func isAlpha(c byte) bool {
	return isAlnum(c) && !isDigit(c)
}

// isDigit reports whether c is ASCII 0-9.
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isAlnum reports whether c is ASCII alphanumeric.
func isAlnum(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
