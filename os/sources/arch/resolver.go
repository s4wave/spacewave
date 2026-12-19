package os_sources_arch

import (
	"cmp"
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
	ordered, edges := topoSortArch(selected, depEdges)
	return ordered, edges, nil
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

// topoSortArch orders selected packages dependencies-first via Kahn sort,
// breaking any remaining Arch runtime dependency cycles deterministically.
func topoSortArch(selected map[string]PackageEntry, depEdges map[string][]string) ([]PackageEntry, map[string][]string) {
	// Compute in-degrees and reverse adjacency lists.
	inDeg := make(map[string]int, len(selected))
	rev := make(map[string][]string, len(selected))
	for name := range selected {
		inDeg[name] = 0
	}
	for pkg, deps := range depEdges {
		for _, dep := range deps {
			inDeg[pkg]++
			rev[dep] = append(rev[dep], pkg)
		}
	}

	// Seed zero-in-degree packages in sorted order.
	var ready []string
	for name, deg := range inDeg {
		if deg == 0 {
			ready = append(ready, name)
		}
	}
	slices.Sort(ready)

	// Drain ready nodes, breaking remaining cycles by lowest in-degree and name.
	emitted := make(map[string]bool, len(selected))
	ordered := make([]PackageEntry, 0, len(selected))
	for len(ordered) < len(selected) {
		if len(ready) == 0 {
			ready = append(ready, pickCycleBreakNode(inDeg, emitted))
		}
		for len(ready) > 0 {
			cur := ready[0]
			ready = ready[1:]
			if emitted[cur] {
				continue
			}
			emitted[cur] = true
			ordered = append(ordered, selected[cur])
			for _, dependent := range rev[cur] {
				if emitted[dependent] {
					continue
				}
				inDeg[dependent]--
				if inDeg[dependent] == 0 {
					ready = append(ready, dependent)
					slices.Sort(ready)
				}
			}
		}
	}
	return ordered, depEdges
}

// pickCycleBreakNode selects the un-emitted package with minimum in-degree,
// breaking ties lexicographically by package name.
func pickCycleBreakNode(inDeg map[string]int, emitted map[string]bool) string {
	// Scan remaining packages to find the lowest in-degree and lexicographic name.
	best := ""
	bestDeg := 0
	for name, deg := range inDeg {
		if emitted[name] {
			continue
		}
		if best == "" || deg < bestDeg || (deg == bestDeg && name < best) {
			best = name
			bestDeg = deg
		}
	}
	return best
}

// parseArchDep parses "name>=1.2-1", "name=2.0", or bare "name".
func parseArchDep(expr string) (string, string, string) {
	// Match multi-character operators before single-character operators.
	s := strings.TrimSpace(expr)
	for _, op := range []string{">=", "<=", "=", ">", "<"} {
		if idx := strings.Index(s, op); idx >= 0 {
			return strings.TrimSpace(s[:idx]), op, strings.TrimSpace(s[idx+len(op):])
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

// compareALPMPart compares alternating numeric and alphabetic segments per ALPM.
func compareALPMPart(a, b string) int {
	// Walk both strings splitting on separators and comparing numeric vs alpha runs.
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for i < len(a) && !isAlnum(a[i]) {
			i++
		}
		for j < len(b) && !isAlnum(b[j]) {
			j++
		}
		if i >= len(a) || j >= len(b) {
			break
		}
		ai, aj := i, j
		aNum := isDigit(a[i])
		bNum := isDigit(b[j])
		for ai < len(a) && isAlnum(a[ai]) && isDigit(a[ai]) == aNum {
			ai++
		}
		for aj < len(b) && isAlnum(b[aj]) && isDigit(b[aj]) == bNum {
			aj++
		}
		if aNum != bNum {
			if aNum {
				return 1
			}
			return -1
		}
		if aNum {
			if c := compareDecimalStrings(a[i:ai], b[j:aj]); c != 0 {
				return c
			}
		} else if c := cmp.Compare(a[i:ai], b[j:aj]); c != 0 {
			return c
		}
		i, j = ai, aj
	}
	return cmp.Compare(len(a)-i, len(b)-j)
}

// compareDecimalStrings compares two unsigned decimal digit strings numerically.
func compareDecimalStrings(a, b string) int {
	// Strip leading zeros and compare length before lexicographic digits.
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return cmp.Compare(a, b)
}

// isDigit reports whether c is ASCII 0-9.
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isAlnum reports whether c is ASCII alphanumeric.
func isAlnum(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
