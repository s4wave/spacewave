// Package layering checks module-wide Go import layering invariants across
// Spacewave packages, rejecting any direct or transitive path from db into
// bldr, from sdk into the bldr build tool, from media into core or bldr, or
// from resource into bldr or core.
package layering

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// modulePath is the Go module path of the Spacewave repository.
const modulePath = "github.com/s4wave/spacewave"

// allowedSDKBldrPackages lists the non-build-tool bldr packages that sdk
// packages may currently reach (pure proto/data definitions and plugin/storage
// contracts). Any other package under bldr is part of the build tool and
// forbidden from sdk's transitive dependency graph.
var allowedSDKBldrPackages = map[string]struct{}{
	"bldr/desktop/update":         {},
	"bldr/entrypoint/storagepath": {},
	"bldr/manifest":               {},
	"bldr/manifest/build":         {},
	"bldr/manifest/builder":       {},
	"bldr/manifest/world":         {},
	"bldr/platform":               {},
	"bldr/plugin":                 {},
	"bldr/plugin/modulekind":      {},
	"bldr/plugin/pluginid":        {},
	"bldr/project":                {},
	"bldr/project/validate":       {},
	"bldr/storage":                {},
	"bldr/storage/controller":     {},
	"bldr/storage/inmem":          {},
	"bldr/storage/volume":         {},
	"bldr/util/packedmsg":         {},
	"bldr/util/valuelist":         {},
}

// Violation describes one forbidden transitive dependency path from a source
// package to a disallowed target package.
type Violation struct {
	// Rule names the layering rule that failed ("db-no-bldr", "sdk-no-build-tool", "media-no-core-or-bldr", or "resource-no-bldr-or-core").
	Rule string
	// Source is the module-relative package path where the violation starts.
	Source string
	// Target is the disallowed module-relative package path reached from Source.
	Target string
	// Path is the shortest sequence of module-relative packages from Source to Target.
	Path []string
}

// String formats v as a single-line diagnostic naming the rule and import chain.
func (v Violation) String() string {
	return v.Rule + ": " + v.Source + " reaches " + v.Target + " via " + strings.Join(v.Path, " -> ")
}

// CheckModule walks every non-test Go source file under repoRoot (plus
// *_test.go files under media/ and resource/), builds the internal package
// import graph across all build tags, and returns every layering violation
// found for db, sdk, media, and resource packages.
func CheckModule(repoRoot string) ([]Violation, error) {
	// Collect direct internal imports for every package and checked test trees.
	adj, testAdj, err := loadImportGraph(repoRoot)
	if err != nil {
		return nil, err
	}

	// Merge non-test and test package keys into deterministic sorted order.
	pkgSet := make(map[string]struct{}, len(adj)+len(testAdj))
	for pkg := range adj {
		pkgSet[pkg] = struct{}{}
	}
	for pkg := range testAdj {
		pkgSet[pkg] = struct{}{}
	}
	pkgs := make([]string, 0, len(pkgSet))
	for pkg := range pkgSet {
		pkgs = append(pkgs, pkg)
	}
	slices.Sort(pkgs)

	// Check every db, sdk, media, and resource package against its layering invariant.
	var violations []Violation
	for _, pkg := range pkgs {
		if pkg == "db" || strings.HasPrefix(pkg, "db/") {
			if path := findShortestForbiddenPath(adj, pkg, isAnyBldrPackage); len(path) > 0 {
				violations = append(violations, Violation{
					Rule:   "db-no-bldr",
					Source: pkg,
					Target: path[len(path)-1],
					Path:   path,
				})
			}
		}
		if pkg == "sdk" || strings.HasPrefix(pkg, "sdk/") {
			if path := findShortestForbiddenPath(adj, pkg, isBuildToolPackage); len(path) > 0 {
				violations = append(violations, Violation{
					Rule:   "sdk-no-build-tool",
					Source: pkg,
					Target: path[len(path)-1],
					Path:   path,
				})
			}
		}
		if isMediaPackage(pkg) {
			if path := findShortestForbiddenPath(adj, pkg, isCoreOrBldrPackage); len(path) > 0 {
				violations = append(violations, Violation{
					Rule:   "media-no-core-or-bldr",
					Source: pkg,
					Target: path[len(path)-1],
					Path:   path,
				})
			} else if path := findShortestTestForbiddenPath(adj, testAdj, pkg, isCoreOrBldrPackage); len(path) > 0 {
				violations = append(violations, Violation{
					Rule:   "media-no-core-or-bldr",
					Source: pkg,
					Target: path[len(path)-1],
					Path:   path,
				})
			}
		}
		if isResourcePackage(pkg) {
			if path := findShortestForbiddenPath(adj, pkg, isCoreOrBldrPackage); len(path) > 0 {
				violations = append(violations, Violation{
					Rule:   "resource-no-bldr-or-core",
					Source: pkg,
					Target: path[len(path)-1],
					Path:   path,
				})
			} else if path := findShortestTestForbiddenPath(adj, testAdj, pkg, isCoreOrBldrPackage); len(path) > 0 {
				violations = append(violations, Violation{
					Rule:   "resource-no-bldr-or-core",
					Source: pkg,
					Target: path[len(path)-1],
					Path:   path,
				})
			}
		}
	}
	return violations, nil
}

// loadImportGraph scans non-test Go files under repoRoot plus *_test.go files
// under media/ and resource/ and returns sorted adjacency lists of
// module-relative internal package imports without mixing test imports into
// the non-test graph.
func loadImportGraph(repoRoot string) (map[string][]string, map[string][]string, error) {
	// Walk the repository tree while skipping generated, vendored, and fixture directories.
	fset := token.NewFileSet()
	edges := make(map[string]map[string]struct{})
	testEdges := make(map[string]map[string]struct{})
	err := filepath.WalkDir(repoRoot, func(fullPath string, d fs.DirEntry, walkErr error) error {
		// Skip excluded directories and non-Go files.
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if shouldSkipDir(repoRoot, fullPath, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		// Record media and resource test imports separately so non-test edges stay clean.
		if strings.HasSuffix(d.Name(), "_test.go") {
			relDir, relErr := filepath.Rel(repoRoot, filepath.Dir(fullPath))
			if relErr != nil {
				return relErr
			}
			slashDir := filepath.ToSlash(relDir)
			if !isMediaPackage(slashDir) && !isResourcePackage(slashDir) {
				return nil
			}
			return recordFileImports(fset, repoRoot, fullPath, testEdges)
		}
		return recordFileImports(fset, repoRoot, fullPath, edges)
	})
	if err != nil {
		return nil, nil, err
	}

	// Convert both edge maps into deterministically sorted adjacency slices.
	return sortAdjacency(edges), sortAdjacency(testEdges), nil
}

// sortAdjacency converts a set-valued edge map into sorted slices per package.
func sortAdjacency(edges map[string]map[string]struct{}) map[string][]string {
	adj := make(map[string][]string, len(edges))
	for pkg, targets := range edges {
		list := make([]string, 0, len(targets))
		for target := range targets {
			list = append(list, target)
		}
		slices.Sort(list)
		adj[pkg] = list
	}
	return adj
}

// shouldSkipDir reports whether dirName under repoRoot should be excluded from
// the module import graph.
func shouldSkipDir(repoRoot, fullPath, dirName string) bool {
	// Always descend into the repository root and skip hidden or vendored trees.
	if fullPath == repoRoot {
		return false
	}
	if strings.HasPrefix(dirName, ".") {
		return true
	}
	switch dirName {
	case "vendor", "node_modules", "testdata", "prototypes", "examples", "third_party":
		return true
	}

	// Skip nested Go modules that own their own dependency graph.
	if _, err := os.Stat(filepath.Join(fullPath, "go.mod")); err == nil {
		return true
	}
	return false
}

// recordFileImports parses the import block of one Go source file and records
// its internal module edges into edges.
func recordFileImports(
	fset *token.FileSet,
	repoRoot string,
	fullPath string,
	edges map[string]map[string]struct{},
) error {
	// Skip files explicitly excluded with //go:build ignore.
	src, err := os.ReadFile(fullPath)
	if err != nil {
		return errors.Wrapf(err, "read %s", fullPath)
	}
	if hasIgnoreBuildTag(string(src)) {
		return nil
	}

	// Parse only the file's import declarations.
	parsed, err := parser.ParseFile(fset, fullPath, src, parser.ImportsOnly)
	if err != nil {
		return errors.Wrapf(err, "parse imports of %s", fullPath)
	}
	relDir, err := filepath.Rel(repoRoot, filepath.Dir(fullPath))
	if err != nil {
		return err
	}
	pkg := filepath.ToSlash(relDir)
	if edges[pkg] == nil {
		edges[pkg] = make(map[string]struct{})
	}

	// Record every internal import within the Spacewave module. The module's
	// root package is ".", as in a relative directory path.
	prefix := modulePath + "/"
	for _, spec := range parsed.Imports {
		impPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		target, ok := strings.CutPrefix(impPath, prefix)
		if impPath == modulePath {
			target, ok = ".", true
		}
		if !ok {
			continue
		}
		if target != pkg {
			edges[pkg][target] = struct{}{}
		}
	}
	return nil
}

// hasIgnoreBuildTag reports whether src begins with a //go:build ignore constraint.
func hasIgnoreBuildTag(src string) bool {
	for line := range strings.Lines(src) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "package ") {
			return false
		}
		if trimmed == "//go:build ignore" || trimmed == "// +build ignore" {
			return true
		}
	}
	return false
}

// isAnyBldrPackage reports whether pkg is the root bldr package or any package under bldr/.
func isAnyBldrPackage(pkg string) bool {
	return pkg == "bldr" || strings.HasPrefix(pkg, "bldr/")
}

// isMediaPackage reports whether pkg is the root media package or lies under media/.
func isMediaPackage(pkg string) bool {
	return pkg == "media" || strings.HasPrefix(pkg, "media/")
}

// isResourcePackage reports whether pkg is the root resource package or lies under resource/.
func isResourcePackage(pkg string) bool {
	return pkg == "resource" || strings.HasPrefix(pkg, "resource/")
}

// isCoreOrBldrPackage reports whether pkg lies under core/ or bldr/.
func isCoreOrBldrPackage(pkg string) bool {
	return pkg == "core" || strings.HasPrefix(pkg, "core/") || isAnyBldrPackage(pkg)
}

// findShortestTestForbiddenPath runs BFS starting from start's direct test-file
// imports in testAdj and expanding through non-test imports in adj.
func findShortestTestForbiddenPath(
	adj map[string][]string,
	testAdj map[string][]string,
	start string,
	forbidden func(string) bool,
) []string {
	// Seed the BFS frontier with start's direct test imports.
	type node struct {
		pkg  string
		path []string
	}
	seen := map[string]struct{}{start: {}}
	var queue []node
	for _, next := range testAdj[start] {
		nextPath := []string{start, next}
		if forbidden(next) {
			return nextPath
		}
		seen[next] = struct{}{}
		queue = append(queue, node{pkg: next, path: nextPath})
	}

	// Expand reachable non-test packages until one matches forbidden.
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur.pkg] {
			if _, ok := seen[next]; ok {
				continue
			}
			nextPath := append(slices.Clone(cur.path), next)
			if forbidden(next) {
				return nextPath
			}
			seen[next] = struct{}{}
			queue = append(queue, node{pkg: next, path: nextPath})
		}
	}
	return nil
}

// isBuildToolPackage reports whether pkg is a bldr build-tool package forbidden
// from sdk's transitive dependency graph.
func isBuildToolPackage(pkg string) bool {
	if !isAnyBldrPackage(pkg) {
		return false
	}
	_, allowed := allowedSDKBldrPackages[pkg]
	return !allowed
}

// findShortestForbiddenPath runs breadth-first search from start and returns
// the shortest path to a package matching forbidden, or nil when none exists.
func findShortestForbiddenPath(
	adj map[string][]string,
	start string,
	forbidden func(string) bool,
) []string {
	// Seed breadth-first search at start so the first hit is a shortest chain.
	type node struct {
		pkg  string
		path []string
	}
	queue := []node{{pkg: start, path: []string{start}}}
	seen := map[string]struct{}{start: {}}

	// Expand reachable internal packages until one matches forbidden.
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur.pkg] {
			if _, ok := seen[next]; ok {
				continue
			}
			nextPath := append(slices.Clone(cur.path), next)
			if forbidden(next) {
				return nextPath
			}
			seen[next] = struct{}{}
			queue = append(queue, node{pkg: next, path: nextPath})
		}
	}
	return nil
}
