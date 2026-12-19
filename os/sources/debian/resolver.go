package os_sources_debian

import (
	"cmp"
	"slices"
	"strings"

	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// depClause represents one comma-separated dependency clause with one or more
// pipe-separated alternatives (e.g. "awk | mawk (>= 1.3)").
type depClause struct {
	// alts lists acceptable package alternatives in preference order.
	alts []depAlt
}

// depAlt represents one package alternative with an optional version predicate.
type depAlt struct {
	// name is the Debian package or virtual Provides name without :any qualifier.
	name string
	// op is one of "", "<<", "<=", "=", ">=", ">>".
	op string
	// version is the target version string when op is non-empty.
	version string
}

// resolvePackages performs deterministic Debian APT dependency resolution,
// checking architecture compatibility, version constraints, virtual Provides,
// Conflicts/Breaks, dependency cycles, and topological install ordering.
func resolvePackages(
	entries []PackageEntry,
	requested []string,
	targetDebArch string,
) ([]PackageEntry, map[string][]string, error) {
	// Index target-compatible candidates (targetDebArch or "all") and virtual Provides.
	byName, providers, foreignArch := indexCandidates(entries, targetDebArch)
	if len(requested) == 0 {
		return nil, nil, errors.Wrap(os_sources.ErrInvalidPin, "at least one Debian package must be requested")
	}

	// Expand requested packages transitively following Pre-Depends and Depends.
	selected := make(map[string]PackageEntry)
	depEdges := make(map[string][]string)
	depSeen := make(map[string]map[string]struct{})
	queue := slices.Clone(requested)
	slices.Sort(queue)
	for len(queue) > 0 {
		reqName := strings.TrimSpace(queue[0])
		queue = queue[1:]
		if reqName == "" {
			continue
		}
		if _, done := selected[reqName]; done {
			continue
		}
		cand, err := pickCandidate(reqName, "", "", byName, providers, foreignArch)
		if err != nil {
			return nil, nil, err
		}
		if _, done := selected[cand.Package]; done {
			continue
		}
		selected[cand.Package] = cand

		// Resolve all Pre-Depends and Depends clauses for cand.
		clauses := append(parseDepClauses(cand.PreDepends), parseDepClauses(cand.Depends)...)
		for _, cl := range clauses {
			depCand, err := pickFromClause(cl, selected, byName, providers, foreignArch)
			if err != nil {
				return nil, nil, errors.Wrapf(err, "package %s (%s)", cand.Package, cand.Version)
			}
			if depCand.Package == cand.Package {
				continue
			}
			if depSeen[cand.Package] == nil {
				depSeen[cand.Package] = make(map[string]struct{})
			}
			if _, exists := depSeen[cand.Package][depCand.Package]; !exists {
				depSeen[cand.Package][depCand.Package] = struct{}{}
				depEdges[cand.Package] = append(depEdges[cand.Package], depCand.Package)
			}
			if _, already := selected[depCand.Package]; !already {
				queue = append(queue, depCand.Package)
			}
		}
	}

	// Fail closed on any Conflicts or Breaks between selected packages.
	if err := checkConflicts(selected); err != nil {
		return nil, nil, err
	}

	// Produce deterministic topological install order (dependencies before dependents).
	ordered, err := topoSortPackages(selected, depEdges)
	if err != nil {
		return nil, nil, err
	}
	return ordered, depEdges, nil
}

// indexCandidates groups compatible packages by name (highest version first)
// and tracks foreign-arch packages so arch mismatches report ErrArchMismatch.
func indexCandidates(entries []PackageEntry, targetDebArch string) (map[string][]PackageEntry, map[string][]PackageEntry, map[string]string) {
	// Partition entries into target-compatible vs foreign-architecture maps.
	byName := make(map[string][]PackageEntry)
	providers := make(map[string][]PackageEntry)
	foreignArch := make(map[string]string)
	for _, e := range entries {
		if e.Architecture != targetDebArch && e.Architecture != "all" {
			foreignArch[e.Package] = e.Architecture
			continue
		}
		byName[e.Package] = append(byName[e.Package], e)
		for _, prov := range parseProvidesNames(e.Provides) {
			providers[prov] = append(providers[prov], e)
		}
	}

	// Sort each candidate list descending by Debian version for deterministic selection.
	sortDesc := func(list []PackageEntry) {
		slices.SortFunc(list, func(a, b PackageEntry) int {
			if c := CompareVersion(b.Version, a.Version); c != 0 {
				return c
			}
			return cmp.Compare(a.Package, b.Package)
		})
	}
	for k := range byName {
		sortDesc(byName[k])
	}
	for k := range providers {
		sortDesc(providers[k])
	}
	return byName, providers, foreignArch
}

// pickFromClause selects the first alternative in cl satisfied by selected or
// the candidate index.
func pickFromClause(
	cl depClause,
	selected map[string]PackageEntry,
	byName map[string][]PackageEntry,
	providers map[string][]PackageEntry,
	foreignArch map[string]string,
) (PackageEntry, error) {
	// Prefer an already-selected alternative before introducing a new package.
	for _, alt := range cl.alts {
		if cur, ok := selected[alt.name]; ok && SatisfiesConstraint(cur.Version, alt.op, alt.version) {
			return cur, nil
		}
	}
	var lastErr error
	for _, alt := range cl.alts {
		cand, err := pickCandidate(alt.name, alt.op, alt.version, byName, providers, foreignArch)
		if err == nil {
			return cand, nil
		}
		lastErr = err
	}
	return PackageEntry{}, lastErr
}

// pickCandidate finds the highest-version compatible package or virtual
// provider satisfying (name, op, ver).
func pickCandidate(
	name string,
	op string,
	ver string,
	byName map[string][]PackageEntry,
	providers map[string][]PackageEntry,
	foreignArch map[string]string,
) (PackageEntry, error) {
	// Check concrete packages first, then virtual Provides, then foreign arch errors.
	for _, cand := range byName[name] {
		if SatisfiesConstraint(cand.Version, op, ver) {
			return cand, nil
		}
	}
	for _, cand := range providers[name] {
		if op == "" || SatisfiesConstraint(cand.Version, op, ver) {
			return cand, nil
		}
	}
	if badArch, isForeign := foreignArch[name]; isForeign {
		return PackageEntry{}, errors.Wrapf(os_sources.ErrArchMismatch, "package %q only available for foreign arch %q", name, badArch)
	}
	return PackageEntry{}, errors.Wrapf(os_sources.ErrUnresolvedDependency, "cannot satisfy %s %s %s", name, op, ver)
}

// checkConflicts fails closed if any selected package Conflicts with or Breaks
// another selected package.
func checkConflicts(selected map[string]PackageEntry) error {
	// Check every selected package's Conflicts and Breaks clauses against selected.
	for _, pkg := range selected {
		clauses := append(parseDepClauses(pkg.Conflicts), parseDepClauses(pkg.Breaks)...)
		for _, cl := range clauses {
			for _, alt := range cl.alts {
				other, ok := selected[alt.name]
				if !ok || other.Package == pkg.Package {
					continue
				}
				if SatisfiesConstraint(other.Version, alt.op, alt.version) {
					return errors.Wrapf(
						os_sources.ErrPackageConflict,
						"package %s (%s) conflicts with %s (%s)",
						pkg.Package,
						pkg.Version,
						other.Package,
						other.Version,
					)
				}
			}
		}
	}
	return nil
}

// topoSortPackages orders selected packages with dependencies first using
// deterministic Kahn topological sort, failing closed on cycles.
func topoSortPackages(selected map[string]PackageEntry, depEdges map[string][]string) ([]PackageEntry, error) {
	// Build in-degree table and reverse adjacency list (dep -> dependents).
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

	// Process ready packages in sorted lexicographic order for determinism.
	var ready []string
	for name, deg := range inDeg {
		if deg == 0 {
			ready = append(ready, name)
		}
	}
	slices.Sort(ready)
	ordered := make([]PackageEntry, 0, len(selected))
	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		ordered = append(ordered, selected[cur])
		for _, dependent := range rev[cur] {
			inDeg[dependent]--
			if inDeg[dependent] == 0 {
				ready = append(ready, dependent)
				slices.Sort(ready)
			}
		}
	}
	if len(ordered) != len(selected) {
		return nil, errors.Wrap(os_sources.ErrDependencyCycle, "cyclic Debian package dependencies detected")
	}
	return ordered, nil
}

// parseDepClauses parses a Debian Depends/Pre-Depends/Conflicts field.
func parseDepClauses(expr string) []depClause {
	// Split on commas for conjunctions and pipes for disjunction alternatives.
	if strings.TrimSpace(expr) == "" {
		return nil
	}
	var out []depClause
	for _, rawClause := range strings.Split(expr, ",") {
		rawClause = strings.TrimSpace(rawClause)
		if rawClause == "" {
			continue
		}
		var alts []depAlt
		for _, rawAlt := range strings.Split(rawClause, "|") {
			if alt, ok := parseDepAlt(rawAlt); ok {
				alts = append(alts, alt)
			}
		}
		if len(alts) > 0 {
			out = append(out, depClause{alts: alts})
		}
	}
	return out
}

// parseDepAlt parses one alternative such as "libc6:any (>= 2.36)".
func parseDepAlt(raw string) (depAlt, bool) {
	// Parse optional parenthesized version constraint after the package name.
	s := strings.TrimSpace(raw)
	if s == "" {
		return depAlt{}, false
	}
	namePart, op, ver := s, "", ""
	if lIdx := strings.IndexByte(s, '('); lIdx >= 0 {
		namePart = strings.TrimSpace(s[:lIdx])
		constraint := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s[lIdx+1:]), ")"))
		if fields := strings.Fields(constraint); len(fields) >= 2 {
			op, ver = fields[0], fields[1]
		}
	}

	// Strip optional multi-arch qualifier such as ":any" or ":native".
	if colon := strings.IndexByte(namePart, ':'); colon >= 0 {
		namePart = namePart[:colon]
	}
	namePart = strings.TrimSpace(namePart)
	if namePart == "" {
		return depAlt{}, false
	}
	return depAlt{name: namePart, op: op, version: ver}, true
}

// parseProvidesNames extracts virtual package names from a Provides header.
func parseProvidesNames(expr string) []string {
	var names []string
	for _, cl := range parseDepClauses(expr) {
		for _, alt := range cl.alts {
			names = append(names, alt.name)
		}
	}
	return names
}
