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

// debProvider pairs a providing PackageEntry with its optional versioned
// Provides value (for example, "libgcc1 (= 1:12.2.0-14+deb12u1)").
type debProvider struct {
	// entry is the concrete Debian package declaring the Provides entry.
	entry PackageEntry
	// providedVersion holds the explicit version from "Provides: virt (= ver)".
	providedVersion string
}

// resolvePackages performs deterministic Debian APT dependency resolution,
// checking architecture compatibility, version constraints, versioned virtual
// Provides, Conflicts/Breaks, Pre-Depends cycles, and deterministic topological
// ordering (breaking legitimate Debian Depends cycles per Policy 7.2).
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
	preDepEdges := make(map[string][]string)
	preDepSeen := make(map[string]map[string]struct{})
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

		// Resolve Pre-Depends first (strict acyclic requirement per Debian Policy 7.2).
		preClauses := parseDepClauses(cand.PreDepends)
		if err := expandClauses(cand, preClauses, true, selected, byName, providers, foreignArch, preDepEdges, preDepSeen, depEdges, depSeen, &queue); err != nil {
			return nil, nil, err
		}

		// Resolve Depends clauses (cycles allowed and broken deterministically below).
		depClauses := parseDepClauses(cand.Depends)
		if err := expandClauses(cand, depClauses, false, selected, byName, providers, foreignArch, preDepEdges, preDepSeen, depEdges, depSeen, &queue); err != nil {
			return nil, nil, err
		}
	}

	// Fail closed on any Conflicts or Breaks between selected packages.
	if err := checkConflicts(selected); err != nil {
		return nil, nil, err
	}

	// Produce deterministic install order enforcing acyclic Pre-Depends.
	ordered, err := topoSortPackages(selected, preDepEdges, depEdges)
	if err != nil {
		return nil, nil, err
	}
	return ordered, depEdges, nil
}

// recordDepEdge adds dst to edges[src] once using seen for deduplication.
func recordDepEdge(src, dst string, edges map[string][]string, seen map[string]map[string]struct{}) {
	// Initialize the per-source set on first edge and append unseen targets.
	if seen[src] == nil {
		seen[src] = make(map[string]struct{})
	}
	if _, exists := seen[src][dst]; !exists {
		seen[src][dst] = struct{}{}
		edges[src] = append(edges[src], dst)
	}
}

// expandClauses resolves each dependency clause for cand, recording Pre-Depends
// and combined dependency edges and queueing newly discovered packages.
func expandClauses(
	cand PackageEntry,
	clauses []depClause,
	isPreDep bool,
	selected map[string]PackageEntry,
	byName map[string][]PackageEntry,
	providers map[string][]debProvider,
	foreignArch map[string]string,
	preDepEdges map[string][]string,
	preDepSeen map[string]map[string]struct{},
	depEdges map[string][]string,
	depSeen map[string]map[string]struct{},
	queue *[]string,
) error {
	// Resolve each clause and append unique edges to the dependency graphs.
	for _, cl := range clauses {
		depCand, err := pickFromClause(cl, selected, byName, providers, foreignArch)
		if err != nil {
			return errors.Wrapf(err, "package %s (%s)", cand.Package, cand.Version)
		}
		if depCand.Package == cand.Package {
			continue
		}
		if isPreDep {
			recordDepEdge(cand.Package, depCand.Package, preDepEdges, preDepSeen)
		}
		recordDepEdge(cand.Package, depCand.Package, depEdges, depSeen)
		if _, already := selected[depCand.Package]; !already {
			*queue = append(*queue, depCand.Package)
		}
	}
	return nil
}

// indexCandidates groups compatible packages by name (highest version first)
// and tracks foreign-arch packages so arch mismatches report ErrArchMismatch.
func indexCandidates(entries []PackageEntry, targetDebArch string) (map[string][]PackageEntry, map[string][]debProvider, map[string]string) {
	// Partition entries into target-compatible vs foreign-architecture maps.
	byName := make(map[string][]PackageEntry)
	providers := make(map[string][]debProvider)
	foreignArch := make(map[string]string)
	for _, e := range entries {
		if e.Architecture != targetDebArch && e.Architecture != "all" {
			foreignArch[e.Package] = e.Architecture
			continue
		}
		byName[e.Package] = append(byName[e.Package], e)
		for _, prov := range parseProvidesEntries(e.Provides) {
			providers[prov.name] = append(providers[prov.name], debProvider{
				entry:           e,
				providedVersion: prov.version,
			})
		}
	}

	// Sort each candidate list descending by Debian version for deterministic selection.
	for k := range byName {
		slices.SortFunc(byName[k], func(a, b PackageEntry) int {
			if c := CompareVersion(b.Version, a.Version); c != 0 {
				return c
			}
			return cmp.Compare(a.Package, b.Package)
		})
	}
	for k := range providers {
		slices.SortFunc(providers[k], func(a, b debProvider) int {
			if c := CompareVersion(b.providedVersion, a.providedVersion); a.providedVersion != "" && b.providedVersion != "" && c != 0 {
				return c
			}
			if c := CompareVersion(b.entry.Version, a.entry.Version); c != 0 {
				return c
			}
			return cmp.Compare(a.entry.Package, b.entry.Package)
		})
	}
	return byName, providers, foreignArch
}

// pickFromClause selects the first alternative in cl satisfied by selected or
// the candidate index.
func pickFromClause(
	cl depClause,
	selected map[string]PackageEntry,
	byName map[string][]PackageEntry,
	providers map[string][]debProvider,
	foreignArch map[string]string,
) (PackageEntry, error) {
	// Prefer an already-selected concrete package or virtual provider first.
	for _, alt := range cl.alts {
		if cur, ok := selected[alt.name]; ok && SatisfiesConstraint(cur.Version, alt.op, alt.version) {
			return cur, nil
		}
		for _, prov := range providers[alt.name] {
			if cur, ok := selected[prov.entry.Package]; ok && cur.Version == prov.entry.Version && satisfiesProvidedVersion(prov, alt.op, alt.version) {
				return cur, nil
			}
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
	providers map[string][]debProvider,
	foreignArch map[string]string,
) (PackageEntry, error) {
	// Check concrete packages first, then virtual Provides, then foreign arch errors.
	for _, cand := range byName[name] {
		if SatisfiesConstraint(cand.Version, op, ver) {
			return cand, nil
		}
	}
	for _, prov := range providers[name] {
		if satisfiesProvidedVersion(prov, op, ver) {
			return prov.entry, nil
		}
	}
	if badArch, isForeign := foreignArch[name]; isForeign {
		return PackageEntry{}, errors.Wrapf(os_sources.ErrArchMismatch, "package %q only available for foreign arch %q", name, badArch)
	}
	return PackageEntry{}, errors.Wrapf(os_sources.ErrUnresolvedDependency, "cannot satisfy %s %s %s", name, op, ver)
}

// satisfiesProvidedVersion checks whether a virtual Provides entry satisfies
// an optional version constraint per Debian Policy 7.5.
func satisfiesProvidedVersion(prov debProvider, op, ver string) bool {
	if op == "" {
		return true
	}
	if prov.providedVersion != "" {
		return SatisfiesConstraint(prov.providedVersion, op, ver)
	}
	return false
}

// checkConflicts fails closed if any selected package Conflicts with or Breaks
// another selected package (concrete or virtual Provides).
func checkConflicts(selected map[string]PackageEntry) error {
	// Index virtual Provides of selected packages for conflict detection.
	selectedProvs := make(map[string][]debProvider)
	for _, pkg := range selected {
		for _, prov := range parseProvidesEntries(pkg.Provides) {
			selectedProvs[prov.name] = append(selectedProvs[prov.name], debProvider{
				entry:           pkg,
				providedVersion: prov.version,
			})
		}
	}

	// Check every selected package's Conflicts and Breaks clauses against selected.
	for _, pkg := range selected {
		clauses := append(parseDepClauses(pkg.Conflicts), parseDepClauses(pkg.Breaks)...)
		for _, cl := range clauses {
			for _, alt := range cl.alts {
				if other, ok := selected[alt.name]; ok && other.Package != pkg.Package {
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
				for _, prov := range selectedProvs[alt.name] {
					if prov.entry.Package == pkg.Package {
						continue
					}
					if satisfiesProvidedVersion(prov, alt.op, alt.version) {
						return errors.Wrapf(
							os_sources.ErrPackageConflict,
							"package %s (%s) conflicts with virtual %s provided by %s (%s)",
							pkg.Package,
							pkg.Version,
							alt.name,
							prov.entry.Package,
							prov.entry.Version,
						)
					}
				}
			}
		}
	}
	return nil
}

// topoSortPackages orders selected packages with dependencies first using
// deterministic Kahn sort. Pre-Depends cycles fail closed per Debian Policy
// 7.2, while legitimate Debian Depends cycles (such as libc6 <-> libgcc-s1)
// are broken deterministically after honoring all Pre-Depends edges.
func topoSortPackages(
	selected map[string]PackageEntry,
	preDepEdges map[string][]string,
	depEdges map[string][]string,
) ([]PackageEntry, error) {
	// Build in-degree tables and reverse adjacency lists for Pre-Depends and Depends.
	preInDeg := make(map[string]int, len(selected))
	preRev := make(map[string][]string, len(selected))
	inDeg := make(map[string]int, len(selected))
	rev := make(map[string][]string, len(selected))
	for name := range selected {
		preInDeg[name] = 0
		inDeg[name] = 0
	}
	for pkg, deps := range preDepEdges {
		for _, dep := range deps {
			preInDeg[pkg]++
			preRev[dep] = append(preRev[dep], pkg)
		}
	}
	for pkg, deps := range depEdges {
		for _, dep := range deps {
			inDeg[pkg]++
			rev[dep] = append(rev[dep], pkg)
		}
	}

	// Drain zero-in-degree nodes in sorted order, breaking Depends-only cycles
	// deterministically while failing closed on any Pre-Depends cycle.
	emitted := make(map[string]bool, len(selected))
	ordered := make([]PackageEntry, 0, len(selected))
	for len(ordered) < len(selected) {
		next, ok := pickNextTopoPackage(selected, emitted, preInDeg, inDeg)
		if !ok {
			return nil, errors.Wrap(os_sources.ErrDependencyCycle, "cyclic Debian Pre-Depends detected")
		}
		emitted[next] = true
		ordered = append(ordered, selected[next])
		for _, dependent := range preRev[next] {
			preInDeg[dependent]--
		}
		for _, dependent := range rev[next] {
			inDeg[dependent]--
		}
	}
	return ordered, nil
}

// pickNextTopoPackage selects the lexicographically smallest unemitted package
// with zero total in-degree, falling back to the lowest-in-degree package with
// zero unsatisfied Pre-Depends when breaking a Debian Depends cycle.
func pickNextTopoPackage(
	selected map[string]PackageEntry,
	emitted map[string]bool,
	preInDeg map[string]int,
	inDeg map[string]int,
) (string, bool) {
	// Collect remaining packages whose Pre-Depends are already satisfied.
	best := ""
	bestDeg := -1
	for name := range selected {
		if emitted[name] || preInDeg[name] > 0 {
			continue
		}
		deg := inDeg[name]
		if best == "" || deg < bestDeg || (deg == bestDeg && name < best) {
			best = name
			bestDeg = deg
		}
	}
	return best, best != ""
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

// parseProvidesEntries extracts virtual package entries (with optional "="
// versions) from a Debian Provides header.
func parseProvidesEntries(expr string) []depAlt {
	var out []depAlt
	for _, cl := range parseDepClauses(expr) {
		out = append(out, cl.alts...)
	}
	return out
}

// parseProvidesNames extracts virtual package names from a Provides header.
func parseProvidesNames(expr string) []string {
	entries := parseProvidesEntries(expr)
	names := make([]string, 0, len(entries))
	for _, alt := range entries {
		names = append(names, alt.name)
	}
	return names
}
