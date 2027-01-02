package os_build_showinfo

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

// PreviewAction states whether a package will be reused from cache or built.
type PreviewAction string

const (
	// PreviewActionReuse indicates a verified cached artifact satisfies the package.
	PreviewActionReuse PreviewAction = "reuse"
	// PreviewActionBuild indicates the package must be compiled in this run.
	PreviewActionBuild PreviewAction = "build"
)

// InvalidationReason explains why a package cannot be reused from cache.
type InvalidationReason string

const (
	// ReasonGlobalConfigChanged indicates the global config or repository revision changed.
	ReasonGlobalConfigChanged InvalidationReason = "global_config_changed"
	// ReasonBuildEnvChanged indicates the build environment, container, or resolver changed.
	ReasonBuildEnvChanged InvalidationReason = "build_env_changed"
	// ReasonPackageInputChanged indicates the package's own metadata, sources, hashes, or config changed.
	ReasonPackageInputChanged InvalidationReason = "package_input_changed"
	// ReasonPatchChanged indicates the package's patch list or patch content digest changed.
	ReasonPatchChanged InvalidationReason = "patch_changed"
	// ReasonPredecessorChanged indicates one or more direct dependencies changed.
	ReasonPredecessorChanged InvalidationReason = "predecessor_changed"
	// ReasonNewPackage indicates the package was not present in the previous graph.
	ReasonNewPackage InvalidationReason = "new_package"
	// ReasonNoCacheEntry indicates no valid cached artifact exists for the package reuse key.
	ReasonNoCacheEntry InvalidationReason = "no_cache_entry"
)

// PreviewPlan is the frozen pre-compilation plan derived from a PackageGraph and cache state.
type PreviewPlan struct {
	// GraphDigest is the producing PackageGraph digest.
	GraphDigest string
	// PlanDigest is a deterministic SHA-256 hex digest of the full preview plan.
	PlanDigest string
	// Nodes lists every planned package in topological build order.
	Nodes []*PreviewNode
	// RemovedPackages lists sorted package names present in the previous graph but absent now.
	RemovedPackages []string
	// RequiredDownloads lists sorted source downloads needed by packages scheduled to build.
	RequiredDownloads []DownloadRequirement
	// AssemblySteps lists the finalization, rootfs, image, and hook steps without removed packages.
	AssemblySteps []AssemblyStep
	// ReuseCount is the number of packages classified as PreviewActionReuse.
	ReuseCount int
	// BuildCount is the number of packages classified as PreviewActionBuild.
	BuildCount int
}

// BuildPreview classifies every package in graph as REUSE or BUILD and builds assembly steps.
func BuildPreview(
	graph *PackageGraph,
	prev *PackageGraph,
	cache map[string]CachedArtifact,
	requested []string,
	hooks []AssemblyStep,
) (*PreviewPlan, error) {
	// Validate that the target graph is populated and has valid build pins.
	if graph == nil || len(graph.Order) == 0 {
		return nil, ErrEmptyGraph
	}
	if err := graph.Pins.Validate(); err != nil {
		return nil, err
	}

	// Compute sorted removed packages and detect global pin changes against prev.
	removed, removedSet := computeRemovedPackages(graph, prev)
	globalConfigChanged, buildEnvChanged := compareGlobalPins(graph.Pins, prev)

	// Classify each package in topological order and collect required downloads.
	plan := &PreviewPlan{
		GraphDigest:     graph.GraphDigest,
		Nodes:           make([]*PreviewNode, 0, len(graph.Order)),
		RemovedPackages: removed,
	}
	requiredDownloads := make([]DownloadRequirement, 0)
	ranks := graph.orderRanks()
	whyTrees := graph.dependencyTrees(requested)
	for _, name := range graph.Order {
		node := graph.Nodes[name]
		downloads := buildNodeDownloads(node)
		previewNode := &PreviewNode{
			Name:                     node.Name,
			Type:                     node.Type,
			Virtual:                  node.Virtual,
			Version:                  node.Version,
			ReuseKey:                 node.ReuseKey,
			DirectPredecessors:       slices.Clone(node.Dependencies),
			Invalidates:              downstreamInvalidations(graph, ranks, node.Name),
			WhyNeeded:                whyNeededPaths(node.Name, whyTrees),
			Downloads:                downloads,
			EstimatedDurationKnown:   false,
			EstimatedDurationSeconds: 0,
		}
		if art, ok := lookupValidCacheArtifact(cache, node.ReuseKey); ok {
			previewNode.Action = PreviewActionReuse
			previewNode.Cached = &art
			plan.ReuseCount++
		} else {
			previewNode.Action = PreviewActionBuild
			previewNode.Reasons = classifyInvalidationReasons(
				graph,
				prev,
				node,
				globalConfigChanged,
				buildEnvChanged,
			)
			plan.BuildCount++
			requiredDownloads = append(requiredDownloads, downloads...)
		}
		plan.Nodes = append(plan.Nodes, previewNode)
	}

	// Sort required downloads, build assembly steps without removed packages, and seal PlanDigest.
	plan.RequiredDownloads = sortDownloadRequirements(requiredDownloads)
	plan.AssemblySteps = buildAssemblySteps(graph, hooks, removedSet)
	plan.PlanDigest = computePlanDigest(plan)
	return plan, nil
}

// computeRemovedPackages returns sorted package names present in prev but absent from graph.
func computeRemovedPackages(graph, prev *PackageGraph) ([]string, map[string]struct{}) {
	// Return nil when there is no previous graph to diff against.
	if prev == nil || len(prev.Nodes) == 0 {
		return nil, nil
	}

	// Collect every package from prev that is no longer present in graph.
	removed := make([]string, 0)
	removedSet := make(map[string]struct{})
	for name := range prev.Nodes {
		if _, exists := graph.Nodes[name]; !exists {
			removed = append(removed, name)
			removedSet[name] = struct{}{}
		}
	}
	slices.Sort(removed)
	return removed, removedSet
}

// compareGlobalPins checks whether global config or build environment pins changed from prev.
func compareGlobalPins(cur *BuildPins, prev *PackageGraph) (bool, bool) {
	// Treat missing pin records as having no detectable global delta.
	if cur == nil || prev == nil || prev.Pins == nil {
		return false, false
	}

	// Compare config/repo pins separately from container/environment/resolver pins.
	prevPins := prev.Pins
	globalConfigChanged := cur.GlobalConfigDigest != prevPins.GlobalConfigDigest ||
		cur.BuildrootRevision != prevPins.BuildrootRevision ||
		cur.SkiffOSRevision != prevPins.SkiffOSRevision
	buildEnvChanged := cur.BuildEnvDigest != prevPins.BuildEnvDigest ||
		cur.ContainerImageDigest != prevPins.ContainerImageDigest ||
		cur.ResolverVersion != prevPins.ResolverVersion
	return globalConfigChanged, buildEnvChanged
}

// lookupValidCacheArtifact returns a cached artifact only when it has an output ref or digest.
func lookupValidCacheArtifact(cache map[string]CachedArtifact, reuseKey string) (CachedArtifact, bool) {
	art, ok := cache[reuseKey]
	if !ok {
		return CachedArtifact{}, false
	}
	if strings.TrimSpace(art.OutputRootRef) == "" && strings.TrimSpace(art.OutputDigest) == "" {
		return CachedArtifact{}, false
	}
	return art, true
}

// classifyInvalidationReasons determines sorted invalidation reasons for a node scheduled to build.
func classifyInvalidationReasons(
	graph *PackageGraph,
	prev *PackageGraph,
	node *PackageNode,
	globalConfigChanged bool,
	buildEnvChanged bool,
) []InvalidationReason {
	// Without a prior graph, only the missing cache entry explains the build.
	if prev == nil {
		return []InvalidationReason{ReasonNoCacheEntry}
	}

	// Mark packages absent from the previous graph as newly added.
	prevNode, existed := prev.Nodes[node.Name]
	if !existed {
		return []InvalidationReason{ReasonNewPackage}
	}

	// Record global config, build environment, patch, package input, and predecessor changes.
	reasons := make([]InvalidationReason, 0, 5)
	if globalConfigChanged {
		reasons = append(reasons, ReasonGlobalConfigChanged)
	}
	if buildEnvChanged {
		reasons = append(reasons, ReasonBuildEnvChanged)
	}
	if node.patchInputDigest(graph.Pins) != prevNode.patchInputDigest(prev.Pins) {
		reasons = append(reasons, ReasonPatchChanged)
	}
	if node.nonPatchInputDigest(graph.Pins) != prevNode.nonPatchInputDigest(prev.Pins) {
		reasons = append(reasons, ReasonPackageInputChanged)
	}
	if predecessorsChanged(graph, prev, node, prevNode) {
		reasons = append(reasons, ReasonPredecessorChanged)
	}

	// Fall back to ReasonNoCacheEntry when nothing changed but the cache lacked the entry.
	if len(reasons) == 0 {
		reasons = append(reasons, ReasonNoCacheEntry)
	}
	slices.Sort(reasons)
	return slices.Compact(reasons)
}

// predecessorsChanged reports whether node's direct dependencies or their reuse keys differ from prevNode.
func predecessorsChanged(graph, prev *PackageGraph, node, prevNode *PackageNode) bool {
	if !slices.Equal(node.Dependencies, prevNode.Dependencies) {
		return true
	}
	for _, dep := range node.Dependencies {
		prevDep, ok := prev.Nodes[dep]
		if !ok {
			return true
		}
		if graph.Nodes[dep].ReuseKey != prevDep.ReuseKey {
			return true
		}
	}
	return false
}

// downstreamInvalidations returns the packages that depend on pkg, in the
// topological order ranks gives.
func downstreamInvalidations(graph *PackageGraph, ranks map[string]int, pkg string) []string {
	// Return nil when pkg has no downstream dependents.
	closure := graph.reverseClosure([]string{pkg})
	if len(closure) <= 1 {
		return nil
	}

	// Order the dependents without pkg, which starts the closure.
	out := closure[1:]
	slices.SortFunc(out, func(a, b string) int { return cmp.Compare(ranks[a], ranks[b]) })
	return out
}

// buildNodeDownloads converts a node's sorted downloads into DownloadRequirement entries.
func buildNodeDownloads(node *PackageNode) []DownloadRequirement {
	// Return nil when the package declares no source downloads.
	if len(node.Downloads) == 0 {
		return nil
	}

	// Emit one DownloadRequirement per sorted archive with hash-file presence recorded.
	sorted := sortedDownloads(node.Downloads)
	hasHash := len(node.Hashes) > 0
	out := make([]DownloadRequirement, 0, len(sorted))
	for _, dl := range sorted {
		out = append(out, DownloadRequirement{
			Package:     node.Name,
			Source:      dl.Source,
			URIs:        slices.Clone(dl.URIs),
			HasHashFile: hasHash,
		})
	}
	return out
}

// sortDownloadRequirements sorts downloads deterministically by package, source, and URIs.
func sortDownloadRequirements(reqs []DownloadRequirement) []DownloadRequirement {
	// Return nil when no downloads are required.
	if len(reqs) == 0 {
		return nil
	}

	// Clone and sort requirements by package name, source filename, and mirror URIs.
	out := slices.Clone(reqs)
	slices.SortFunc(out, func(a, b DownloadRequirement) int {
		if c := cmp.Compare(a.Package, b.Package); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Source, b.Source); c != 0 {
			return c
		}
		return slices.Compare(a.URIs, b.URIs)
	})
	return out
}

// buildAssemblySteps constructs default finalization, rootfs, and image steps plus filtered hooks.
func buildAssemblySteps(
	graph *PackageGraph,
	hooks []AssemblyStep,
	removedSet map[string]struct{},
) []AssemblyStep {
	// Partition active packages into target, rootfs, and image assembly inputs.
	targetInputs := make([]string, 0)
	rootfsInputs := make([]string, 0)
	imageInputs := make([]string, 0)
	for _, name := range graph.Order {
		node := graph.Nodes[name]
		if node.InstallTarget || node.Type == "target" {
			targetInputs = append(targetInputs, name)
		}
		if node.Type == "rootfs" {
			rootfsInputs = append(rootfsInputs, name)
		}
		if node.InstallImages {
			imageInputs = append(imageInputs, name)
		}
	}
	if len(rootfsInputs) == 0 {
		rootfsInputs = []string{"target-finalize"}
	}
	imageInputs = append(imageInputs, "rootfs")

	// Assemble default Buildroot post-package steps.
	steps := make([]AssemblyStep, 0, 3+len(hooks))
	steps = append(steps,
		AssemblyStep{
			Name:     "target-finalize",
			Kind:     "finalize",
			Inputs:   targetInputs,
			Required: true,
		},
		AssemblyStep{
			Name:     "rootfs",
			Kind:     "rootfs",
			Inputs:   rootfsInputs,
			Required: true,
		},
		AssemblyStep{
			Name:     "image-assemble",
			Kind:     "image",
			Inputs:   imageInputs,
			Required: true,
		},
	)

	// Append caller-provided hooks with any removed packages stripped from their inputs.
	for _, hook := range hooks {
		filteredInputs := make([]string, 0, len(hook.Inputs))
		for _, in := range hook.Inputs {
			if _, isRemoved := removedSet[in]; isRemoved {
				continue
			}
			filteredInputs = append(filteredInputs, in)
		}
		steps = append(steps, AssemblyStep{
			Name:     hook.Name,
			Kind:     hook.Kind,
			Inputs:   filteredInputs,
			Required: hook.Required,
		})
	}
	return steps
}

// computePlanDigest computes a deterministic SHA-256 hex digest over the entire PreviewPlan.
func computePlanDigest(plan *PreviewPlan) string {
	// Hash the producing graph digest and each planned node's action, reasons, and cache ref.
	hasher := sha256.New()
	writeHashField(hasher, "graph_digest", plan.GraphDigest)
	for _, node := range plan.Nodes {
		writeHashField(hasher, "node.name", node.Name)
		writeHashField(hasher, "node.reuse_key", node.ReuseKey)
		writeHashField(hasher, "node.action", string(node.Action))
		for _, reason := range node.Reasons {
			writeHashField(hasher, "node.reason", string(reason))
		}
		if node.Cached != nil {
			writeHashField(hasher, "node.cached.task_key", node.Cached.TaskKey)
			writeHashField(hasher, "node.cached.root_ref", node.Cached.OutputRootRef)
			writeHashField(hasher, "node.cached.output_digest", node.Cached.OutputDigest)
		}
	}

	// Hash removed packages, required downloads, and assembly steps.
	for _, removed := range plan.RemovedPackages {
		writeHashField(hasher, "removed", removed)
	}
	for _, dl := range plan.RequiredDownloads {
		writeHashField(hasher, "download.pkg", dl.Package)
		writeHashField(hasher, "download.source", dl.Source)
		writeHashBool(hasher, "download.has_hash", dl.HasHashFile)
		for _, uri := range dl.URIs {
			writeHashField(hasher, "download.uri", uri)
		}
	}
	for _, step := range plan.AssemblySteps {
		writeHashField(hasher, "assembly.name", step.Name)
		writeHashField(hasher, "assembly.kind", step.Kind)
		writeHashBool(hasher, "assembly.required", step.Required)
		for _, in := range step.Inputs {
			writeHashField(hasher, "assembly.input", in)
		}
	}
	return hex.EncodeToString(hasher.Sum(nil))
}
