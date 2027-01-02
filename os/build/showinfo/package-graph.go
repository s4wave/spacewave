// Package os_build_showinfo parses Buildroot make show-info package graphs,
// computes deterministic reuse keys and rebuild previews, and verifies actual
// package execution against the preview plan.
package os_build_showinfo

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// PackageGraph holds the validated, topologically ordered Buildroot package DAG.
type PackageGraph struct {
	// Nodes maps each package name to its parsed metadata and computed reuse key.
	Nodes map[string]*PackageNode
	// Order lists all package names in deterministic topological build order.
	Order []string
	// Pins holds the build pins used to compute reuse keys for this graph.
	Pins *BuildPins
	// GraphDigest is a deterministic SHA-256 hex digest of the full package graph.
	GraphDigest string
}

// ParseShowInfo parses Buildroot make show-info JSON into a validated PackageGraph.
func ParseShowInfo(raw []byte, pins *BuildPins) (*PackageGraph, error) {
	// Reject calls whose build pins do not authorize deterministic reuse keys.
	if err := pins.Validate(); err != nil {
		return nil, err
	}

	// Parse the raw show-info JSON payload as a top-level object.
	var parser fastjson.Parser
	rootVal, err := parser.ParseBytes(raw)
	if err != nil {
		return nil, errors.Wrap(err, "showinfo: parse json")
	}
	rootObj, err := rootVal.Object()
	if err != nil {
		return nil, errors.Wrap(err, "showinfo: root must be a json object")
	}
	if rootObj.Len() == 0 {
		return nil, ErrEmptyGraph
	}

	// Decode every package entry from the top-level show-info map.
	nodes := make(map[string]*PackageNode, rootObj.Len())
	var parseErr error
	rootObj.Visit(func(key []byte, val *fastjson.Value) {
		// Stop decoding once a previous entry failed to parse.
		if parseErr != nil {
			return
		}

		// Decode the current package entry and record it under its map key.
		name := string(key)
		node, err := parsePackageNode(name, val)
		if err != nil {
			parseErr = err
			return
		}
		nodes[name] = node
	})
	if parseErr != nil {
		return nil, parseErr
	}

	// Validate edges, sort topologically, and compute reuse keys and graph digest.
	return buildPackageGraph(nodes, pins)
}

// AffectedClosure returns the reverse-dependency closure of changed packages in topological order.
func (g *PackageGraph) AffectedClosure(changed []string) []string {
	// Return nil when the graph has no nodes or no seeds were given.
	if g == nil || len(g.Nodes) == 0 || len(changed) == 0 {
		return nil
	}

	// Put the closure in the graph's deterministic topological order.
	affected := g.reverseClosure(changed)
	rank := g.orderRanks()
	slices.SortFunc(affected, func(a, b string) int { return cmp.Compare(rank[a], rank[b]) })
	return affected
}

// reverseClosure returns the changed packages that are in the graph and every
// package that depends on one, in no useful order.
func (g *PackageGraph) reverseClosure(changed []string) []string {
	// Seed the BFS queue with every changed package present in the graph.
	visited := make(map[string]struct{}, len(changed))
	queue := make([]string, 0, len(changed))
	for _, name := range changed {
		if _, exists := g.Nodes[name]; !exists {
			continue
		}
		if _, seen := visited[name]; seen {
			continue
		}
		visited[name] = struct{}{}
		queue = append(queue, name)
	}

	// Walk reverse-dependency edges until every affected package is queued.
	for head := 0; head < len(queue); head++ {
		for _, rev := range g.Nodes[queue[head]].ReverseDependencies {
			if _, seen := visited[rev]; seen {
				continue
			}
			visited[rev] = struct{}{}
			queue = append(queue, rev)
		}
	}
	return queue
}

// orderRanks maps each package to its position in the topological order.
func (g *PackageGraph) orderRanks() map[string]int {
	rank := make(map[string]int, len(g.Order))
	for i, name := range g.Order {
		rank[name] = i
	}
	return rank
}

// WhyNeeded returns shortest deterministic dependency paths from requested roots down to pkg.
func (g *PackageGraph) WhyNeeded(pkg string, requested []string) [][]string {
	// Return nil if the graph is empty or does not contain pkg.
	if g == nil {
		return nil
	}
	if _, ok := g.Nodes[pkg]; !ok {
		return nil
	}
	return whyNeededPaths(pkg, g.dependencyTrees(requested))
}

// dependencyTrees builds the shortest-path tree of each requested root, or of
// each package nothing depends on when none is requested. One set of trees
// answers WhyNeeded for every package of the graph.
func (g *PackageGraph) dependencyTrees(requested []string) []dependencyTree {
	// Run one BFS per root over the sorted Dependencies, so the first parent of
	// a package lies on its shortest path and is deterministic.
	roots := g.resolveWhyRoots(requested)
	trees := make([]dependencyTree, 0, len(roots))
	for _, root := range roots {
		parents := map[string]string{root: ""}
		queue := []string{root}
		for head := 0; head < len(queue); head++ {
			for _, dep := range g.Nodes[queue[head]].Dependencies {
				if _, seen := parents[dep]; seen {
					continue
				}
				parents[dep] = queue[head]
				queue = append(queue, dep)
			}
		}
		trees = append(trees, dependencyTree{root: root, parents: parents})
	}
	return trees
}

// whyNeededPaths returns the path to pkg in each tree that reaches it, ordered
// by length and then lexicographically.
func whyNeededPaths(pkg string, trees []dependencyTree) [][]string {
	// Report no paths for a graph without roots.
	if len(trees) == 0 {
		return nil
	}

	// Follow the parents from pkg to each root that reaches it.
	paths := make([][]string, 0, len(trees))
	for _, tree := range trees {
		if _, reached := tree.parents[pkg]; !reached {
			continue
		}
		path := []string{pkg}
		for cur := pkg; cur != tree.root; {
			cur = tree.parents[cur]
			path = append(path, cur)
		}
		slices.Reverse(path)
		paths = append(paths, path)
	}

	// Order paths by length and then lexicographically for stable output.
	slices.SortFunc(paths, func(a, b []string) int {
		if c := cmp.Compare(len(a), len(b)); c != 0 {
			return c
		}
		return slices.Compare(a, b)
	})
	return paths
}

// dependencyTree is the shortest-path tree of the packages one root needs.
type dependencyTree struct {
	// root is the package the paths start from.
	root string
	// parents maps each reached package to the one before it on its path.
	parents map[string]string
}

// Subgraph returns a new PackageGraph containing roots and all their transitive dependencies.
func (g *PackageGraph) Subgraph(roots []string) (*PackageGraph, error) {
	// Validate the receiver and requested roots before traversing dependencies.
	if g == nil || len(roots) == 0 {
		return nil, ErrEmptyGraph
	}
	for _, root := range roots {
		if _, ok := g.Nodes[root]; !ok {
			return nil, errors.Wrapf(ErrUnknownPackage, "package %s not found", root)
		}
	}

	// Collect roots and every transitive dependency via BFS along forward edges.
	keep := make(map[string]struct{}, len(roots))
	queue := make([]string, 0, len(roots))
	for _, root := range roots {
		if _, seen := keep[root]; seen {
			continue
		}
		keep[root] = struct{}{}
		queue = append(queue, root)
	}
	for head := 0; head < len(queue); head++ {
		node := g.Nodes[queue[head]]
		for _, dep := range node.Dependencies {
			if _, seen := keep[dep]; seen {
				continue
			}
			keep[dep] = struct{}{}
			queue = append(queue, dep)
		}
	}

	// Clone all retained nodes and rebuild reverse edges, order, reuse keys, and digest.
	subNodes := make(map[string]*PackageNode, len(keep))
	for name := range keep {
		cloned := g.Nodes[name].clone()
		cloned.ReverseDependencies = nil
		cloned.ReuseKey = ""
		subNodes[name] = cloned
	}
	return buildPackageGraph(subNodes, g.Pins)
}

// ComputeReuseKeysWithPredecessors computes effective reuse keys using actual predecessor digests when provided.
func (g *PackageGraph) ComputeReuseKeysWithPredecessors(predecessorDigests map[string]string) map[string]string {
	// Return an empty map when the graph has no packages.
	if g == nil || len(g.Order) == 0 {
		return map[string]string{}
	}

	// Walk packages in topological order, substituting actual predecessor digests when present.
	globalDigest := g.Pins.GlobalDigest()
	effective := make(map[string]string, len(g.Order))
	for _, name := range g.Order {
		node := g.Nodes[name]
		depKeys := make(map[string]string, len(node.Dependencies))
		for _, dep := range node.Dependencies {
			if actualDigest := predecessorDigests[dep]; actualDigest != "" {
				depKeys[dep] = actualDigest
			} else {
				depKeys[dep] = effective[dep]
			}
		}
		effective[name] = computeNodeReuseKey(globalDigest, node, g.Pins, depKeys)
	}
	return effective
}

// resolveWhyRoots returns sorted existing requested roots or all packages with zero reverse dependencies.
func (g *PackageGraph) resolveWhyRoots(requested []string) []string {
	// Use explicit requested roots when provided, filtering to existing packages.
	if len(requested) > 0 {
		seen := make(map[string]struct{}, len(requested))
		roots := make([]string, 0, len(requested))
		for _, name := range requested {
			if _, exists := g.Nodes[name]; !exists {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			roots = append(roots, name)
		}
		slices.Sort(roots)
		return roots
	}

	// Fall back to all top-level packages that have no reverse dependencies.
	roots := make([]string, 0)
	for name, node := range g.Nodes {
		if len(node.ReverseDependencies) == 0 {
			roots = append(roots, name)
		}
	}
	slices.Sort(roots)
	return roots
}

// buildPackageGraph validates edges, computes topological order and reuse keys, and seals GraphDigest.
func buildPackageGraph(nodes map[string]*PackageNode, pins *BuildPins) (*PackageGraph, error) {
	// Reject empty node sets and validate pins before building the graph.
	if len(nodes) == 0 {
		return nil, ErrEmptyGraph
	}
	if err := pins.Validate(); err != nil {
		return nil, err
	}

	// Validate all forward dependency edges in sorted package order and rebuild reverse edges.
	names := slices.Sorted(maps.Keys(nodes))
	for _, name := range names {
		nodes[name].ReverseDependencies = nil
	}
	for _, name := range names {
		node := nodes[name]
		for _, dep := range node.Dependencies {
			depNode, exists := nodes[dep]
			if !exists {
				return nil, &UnresolvedDependencyError{
					Package:    name,
					Dependency: dep,
				}
			}
			depNode.ReverseDependencies = append(depNode.ReverseDependencies, name)
		}
	}
	for _, name := range names {
		nodes[name].ReverseDependencies = dedupeSortedStrings(nodes[name].ReverseDependencies)
	}

	// Run Kahn's algorithm with deterministic alphabetical tie-breaking.
	order, inDegree := topoSortNodes(nodes, names)
	if len(order) < len(names) {
		cyclePath := findDependencyCycle(nodes, names, inDegree)
		return nil, &DependencyCycleError{Path: cyclePath}
	}

	// Compute deterministic reuse keys in topological order and hash the full graph.
	globalDigest := pins.GlobalDigest()
	reuseKeys := make(map[string]string, len(order))
	for _, name := range order {
		node := nodes[name]
		node.ReuseKey = computeNodeReuseKey(globalDigest, node, pins, reuseKeys)
		reuseKeys[name] = node.ReuseKey
	}
	graphDigest := computeGraphDigest(globalDigest, nodes, order)

	// Assemble and return the finalized PackageGraph.
	return &PackageGraph{
		Nodes:       nodes,
		Order:       order,
		Pins:        pins,
		GraphDigest: graphDigest,
	}, nil
}

// parsePackageNode decodes one package object from Buildroot show-info JSON.
func parsePackageNode(name string, val *fastjson.Value) (*PackageNode, error) {
	// Require every top-level package entry to be a JSON object.
	if _, err := val.Object(); err != nil {
		return nil, errors.Wrapf(err, "showinfo: package %s must be a json object", name)
	}

	// Extract scalar metadata, directory paths, and installation flags.
	node := &PackageNode{
		Name:                name,
		Type:                string(val.GetStringBytes("type")),
		Virtual:             val.GetBool("virtual"),
		Version:             string(val.GetStringBytes("version")),
		Licenses:            string(val.GetStringBytes("licenses")),
		LicenseFiles:        extractStringArray(val, "license_files"),
		Redistributable:     val.GetBool("redistributable"),
		DlDir:               string(val.GetStringBytes("dl_dir")),
		Downloads:           extractDownloads(val),
		Hashes:              extractStringArray(val, "hashes"),
		Patches:             extractStringArray(val, "patches"),
		PackageDir:          string(val.GetStringBytes("package_dir")),
		StampDir:            string(val.GetStringBytes("stamp_dir")),
		SourceDir:           string(val.GetStringBytes("source_dir")),
		BuildDir:            string(val.GetStringBytes("build_dir")),
		InstallTarget:       val.GetBool("install_target"),
		InstallStaging:      val.GetBool("install_staging"),
		InstallImages:       val.GetBool("install_images"),
		Dependencies:        dedupeSortedStrings(extractStringArray(val, "dependencies")),
		ReverseDependencies: dedupeSortedStrings(extractStringArray(val, "reverse_dependencies")),
		CPEID:               string(val.GetStringBytes("cpe-id")),
		IgnoreCVEs:          extractStringArray(val, "ignore_cves"),
	}
	return node, nil
}

// extractStringArray reads a JSON string array field from val, returning nil when absent.
func extractStringArray(val *fastjson.Value, key string) []string {
	// Return nil when the field is absent or empty.
	arr := val.GetArray(key)
	if len(arr) == 0 {
		return nil
	}

	// Copy each JSON string element into a Go string slice.
	out := make([]string, 0, len(arr))
	for _, elem := range arr {
		out = append(out, string(elem.GetStringBytes()))
	}
	return out
}

// extractDownloads reads the downloads array of source and URI records from val.
func extractDownloads(val *fastjson.Value) []DownloadSource {
	// Return nil when the package declares no download entries.
	arr := val.GetArray("downloads")
	if len(arr) == 0 {
		return nil
	}

	// Decode each download object's archive filename and mirror URIs.
	out := make([]DownloadSource, 0, len(arr))
	for _, elem := range arr {
		out = append(out, DownloadSource{
			Source: string(elem.GetStringBytes("source")),
			URIs:   extractStringArray(elem, "uris"),
		})
	}
	return out
}

// topoSortNodes computes Kahn's topological ordering with alphabetical tie-breaking.
func topoSortNodes(nodes map[string]*PackageNode, sortedNames []string) ([]string, map[string]int) {
	// Initialize each node's in-degree from its direct dependencies and seed the min-heap.
	inDegree := make(map[string]int, len(sortedNames))
	ready := make([]string, 0, len(sortedNames))
	for _, name := range sortedNames {
		deg := len(nodes[name].Dependencies)
		inDegree[name] = deg
		if deg == 0 {
			ready = pushMinString(ready, name)
		}
	}

	// Pop the lexicographically smallest ready package and release its dependents.
	order := make([]string, 0, len(sortedNames))
	for len(ready) > 0 {
		var cur string
		ready, cur = popMinString(ready)
		order = append(order, cur)
		for _, rev := range nodes[cur].ReverseDependencies {
			inDegree[rev]--
			if inDegree[rev] == 0 {
				ready = pushMinString(ready, rev)
			}
		}
	}
	return order, inDegree
}

// findDependencyCycle extracts a deterministic cycle path among nodes left with non-zero in-degree.
func findDependencyCycle(nodes map[string]*PackageNode, sortedNames []string, inDegree map[string]int) []string {
	// Track DFS visitation states: 0=unvisited, 1=visiting, 2=done.
	state := make(map[string]uint8, len(sortedNames))
	pos := make(map[string]int, len(sortedNames))
	stack := make([]string, 0, len(sortedNames))

	// Define a recursive DFS walk along sorted forward dependency edges.
	var dfs func(cur string) []string
	dfs = func(cur string) []string {
		// Push cur onto the active path and mark it visiting.
		state[cur] = 1
		pos[cur] = len(stack)
		stack = append(stack, cur)

		// Follow cyclic-subgraph dependencies until a back-edge closes a cycle.
		for _, dep := range nodes[cur].Dependencies {
			if inDegree[dep] == 0 {
				continue
			}
			if state[dep] == 1 {
				cycle := slices.Clone(stack[pos[dep]:])
				return append(cycle, dep)
			}
			if state[dep] == 0 {
				if cycle := dfs(dep); len(cycle) > 0 {
					return cycle
				}
			}
		}

		// Pop cur from the active path and mark it completely explored.
		stack = stack[:len(stack)-1]
		delete(pos, cur)
		state[cur] = 2
		return nil
	}

	// Search remaining nodes in sorted name order to produce a deterministic cycle path.
	for _, name := range sortedNames {
		if inDegree[name] == 0 || state[name] != 0 {
			continue
		}
		if cycle := dfs(name); len(cycle) > 0 {
			return cycle
		}
	}
	return nil
}

// computeNodeReuseKey hashes the global digest, node input digest, and direct predecessor keys.
func computeNodeReuseKey(
	globalDigest string,
	node *PackageNode,
	pins *BuildPins,
	depKeys map[string]string,
) string {
	// Bind global pins, package inputs, and sorted direct predecessor keys.
	hasher := sha256.New()
	writeHashField(hasher, "global_digest", globalDigest)
	writeHashField(hasher, "input_digest", node.InputDigest(pins))
	for _, dep := range node.Dependencies {
		writeHashField(hasher, "dep.name", dep)
		writeHashField(hasher, "dep.key", depKeys[dep])
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// computeGraphDigest hashes the global pin digest and every node's key and edges in topological order.
func computeGraphDigest(globalDigest string, nodes map[string]*PackageNode, order []string) string {
	// Hash global pins followed by every package's reuse key and forward edges.
	hasher := sha256.New()
	writeHashField(hasher, "global_digest", globalDigest)
	for _, name := range order {
		node := nodes[name]
		writeHashField(hasher, "node.name", name)
		writeHashField(hasher, "node.reuse_key", node.ReuseKey)
		for _, dep := range node.Dependencies {
			writeHashField(hasher, "node.dep", dep)
		}
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// dedupeSortedStrings returns a sorted, deduplicated copy of values.
func dedupeSortedStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

// pushMinString inserts value into a binary min-heap slice of strings.
func pushMinString(heap []string, value string) []string {
	heap = append(heap, value)
	idx := len(heap) - 1
	for idx > 0 {
		parent := (idx - 1) / 2
		if heap[parent] <= heap[idx] {
			break
		}
		heap[parent], heap[idx] = heap[idx], heap[parent]
		idx = parent
	}
	return heap
}

// popMinString removes and returns the smallest string from a non-empty binary min-heap slice.
func popMinString(heap []string) ([]string, string) {
	// Swap the root with the last element and shrink the heap.
	minVal := heap[0]
	last := len(heap) - 1
	heap[0] = heap[last]
	heap = heap[:last]

	// Sift the replacement root down until the min-heap invariant holds.
	idx := 0
	for {
		left := 2*idx + 1
		if left >= len(heap) {
			break
		}
		smallest := left
		if right := left + 1; right < len(heap) && heap[right] < heap[left] {
			smallest = right
		}
		if heap[idx] <= heap[smallest] {
			break
		}
		heap[idx], heap[smallest] = heap[smallest], heap[idx]
		idx = smallest
	}
	return heap, minVal
}
