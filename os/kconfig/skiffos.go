package os_kconfig

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// layerVisitState tracks DFS traversal status for one SkiffOS layer name.
type layerVisitState uint8

const (
	// layerUnvisited indicates the layer has not been expanded yet.
	layerUnvisited layerVisitState = iota
	// layerVisited indicates the layer and its dependencies were expanded.
	layerVisited
	// layerMissing indicates the layer was absent from pinned sources.
	layerMissing
)

// SkiffOSProject holds the read-only layer catalog and override stages scanned
// from a pinned SkiffOS checkout or fixture directory.
type SkiffOSProject struct {
	// SourceRoot is the absolute read-only SkiffOS root directory.
	SourceRoot string
	// ExtraRoots holds the absolute read-only extra config roots in precedence order.
	ExtraRoots []string
	// Layers maps discovered "<category>/<name>" layer names to their read-only definitions.
	Layers map[string]*SkiffLayer
	// BasePre holds configs-base/pre when present.
	BasePre *SkiffLayer
	// BasePost holds configs-base/post when present.
	BasePost *SkiffLayer
	// RepoOverrides holds overrides/ when present.
	RepoOverrides *SkiffLayer
	// WorkspaceOverrides maps workspace names to overrides/workspaces/<ws> definitions.
	WorkspaceOverrides map[string]*SkiffLayer
}

// LoadSkiffOSProject scans a SkiffOS checkout or fixture directory strictly
// read-only, discovering <category>/<name> layers under extraRoots first and
// then configs/, along with base pre/post and override stages.
func LoadSkiffOSProject(sourceRoot string, extraRoots []string) (*SkiffOSProject, error) {
	// Validate that sourceRoot exists and is a readable directory.
	if strings.TrimSpace(sourceRoot) == "" {
		return nil, errors.Wrap(ErrMissingSource, "source root cannot be empty")
	}
	absRoot, err := filepath.Abs(sourceRoot)
	if err != nil {
		return nil, errors.Wrap(ErrMissingSource, err.Error())
	}
	info, err := os.Stat(absRoot)
	if err != nil || !info.IsDir() {
		return nil, errors.Wrapf(ErrMissingSource, "skiffos root %q is not a directory", absRoot)
	}

	// Initialize the read-only project container.
	proj := &SkiffOSProject{
		SourceRoot:         absRoot,
		ExtraRoots:         make([]string, 0, len(extraRoots)),
		Layers:             make(map[string]*SkiffLayer),
		WorkspaceOverrides: make(map[string]*SkiffLayer),
	}

	// Scan extra config roots first so they take precedence over configs/.
	for _, extra := range extraRoots {
		if strings.TrimSpace(extra) == "" {
			continue
		}
		absExtra, absErr := filepath.Abs(extra)
		if absErr != nil {
			return nil, errors.Wrap(ErrMissingSource, absErr.Error())
		}
		extraInfo, statErr := os.Stat(absExtra)
		if statErr != nil || !extraInfo.IsDir() {
			return nil, errors.Wrapf(ErrMissingSource, "extra config root %q is not a directory", absExtra)
		}
		proj.ExtraRoots = append(proj.ExtraRoots, absExtra)
		if scanErr := scanConfigRoot(absRoot, absExtra, proj.Layers); scanErr != nil {
			return nil, scanErr
		}
	}

	// Scan the primary configs/ directory when present and contained within sourceRoot.
	realSourceRoot, rootErr := resolveContainRoot(absRoot)
	if rootErr != nil {
		return nil, rootErr
	}
	configsDir := filepath.Join(absRoot, "configs")
	if _, ok, statErr := statOptionalContainedDir(realSourceRoot, configsDir); statErr != nil {
		return nil, statErr
	} else if ok {
		if scanErr := scanConfigRoot(absRoot, configsDir, proj.Layers); scanErr != nil {
			return nil, scanErr
		}
	}

	// Scan optional configs-base/pre, configs-base/post, and overrides/ stages.
	if pre, scanErr := scanOptionalStage(absRoot, filepath.Join(absRoot, "configs-base", "pre"), "configs-base/pre"); scanErr != nil {
		return nil, scanErr
	} else {
		proj.BasePre = pre
	}
	if post, scanErr := scanOptionalStage(absRoot, filepath.Join(absRoot, "configs-base", "post"), "configs-base/post"); scanErr != nil {
		return nil, scanErr
	} else {
		proj.BasePost = post
	}
	if repoOv, scanErr := scanOptionalStage(absRoot, filepath.Join(absRoot, "overrides"), "overrides"); scanErr != nil {
		return nil, scanErr
	} else {
		proj.RepoOverrides = repoOv
	}

	// Scan per-workspace overrides under overrides/workspaces/<ws>.
	wsRoot := filepath.Join(absRoot, "overrides", "workspaces")
	if wsInfo, statErr := os.Stat(wsRoot); statErr == nil && wsInfo.IsDir() {
		entries, readErr := os.ReadDir(wsRoot)
		if readErr != nil {
			return nil, errors.Wrap(readErr, "read overrides/workspaces")
		}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			wsName := entry.Name()
			wsDir := filepath.Join(wsRoot, wsName)
			wsLayer, scanErr := scanLayerDir(absRoot, wsDir, "overrides/workspaces/"+wsName)
			if scanErr != nil {
				return nil, scanErr
			}
			proj.WorkspaceOverrides[wsName] = wsLayer
		}
	}

	return proj, nil
}

// AvailableLayers returns the read-only layer definitions in name order.
// The caller owns the slice. The project retains the definitions.
func (p *SkiffOSProject) AvailableLayers() []*SkiffLayer {
	if p == nil || len(p.Layers) == 0 {
		return nil
	}

	// Sort by the lookup key used during dependency resolution.
	layers := make([]*SkiffLayer, 0, len(p.Layers))
	for _, name := range slices.Sorted(maps.Keys(p.Layers)) {
		if layer := p.Layers[name]; layer != nil {
			layers = append(layers, layer)
		}
	}
	return layers
}

// ResolveLayers expands SkiffOS layer dependencies in enumerate_configs.sh
// merge order, deduplicates shared dependencies with RequiredBy links, detects
// cycles, missing layers, and override overlaps, and computes PlanDigest.
func (p *SkiffOSProject) ResolveLayers(
	requested []LayerSpec,
	workspaceName string,
) (*ResolvedSkiffPlan, error) {
	// Require an initialized project before resolving layers.
	if p == nil {
		return nil, errors.Wrap(ErrMissingSource, "skiffos project is nil")
	}

	// Normalize requested specs and check for dependency override overlaps.
	plan := &ResolvedSkiffPlan{
		WorkspaceName: workspaceName,
	}
	specByName := make(map[string]LayerSpec, len(requested))
	requestedSet := make(map[string]bool, len(requested))
	requestedOrder := make([]string, 0, len(requested))
	for _, spec := range requested {
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			continue
		}
		if !requestedSet[name] {
			requestedSet[name] = true
			requestedOrder = append(requestedOrder, name)
		}
		spec.Name = name
		specByName[name] = spec

		overlaps := findStringOverlap(spec.AddedDependencies, spec.RemovedDependencies)
		for _, dep := range overlaps {
			plan.Blocked = true
			plan.Diagnostics = append(plan.Diagnostics, &Diagnostic{
				Severity:  DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
				Code:      DiagnosticCode_DIAGNOSTIC_CODE_LAYER_OVERRIDE_OVERLAP,
				LayerName: name,
				Message:   "layer " + name + " lists dependency " + dep + " in both added and removed overrides",
			})
		}
	}
	plan.RequestedLayers = slices.Clone(requestedOrder)

	// Initialize dependency graph tracking and typed DFS visit states.
	directDeps := make(map[string][]string)
	requiredBy := make(map[string][]string)
	var expandedOrder []string
	visitState := make(map[string]layerVisitState)
	visiting := make([]string, 0, 16)
	visitingIdx := make(map[string]int)
	cycleReported := make(map[string]bool)

	// Walk requested layers depth-first so each layer's dependencies precede it
	// in-place (matching SkiffOS scripts/enumerate_configs.sh) while detecting cycles.
	var visit func(layerName string, parent string)
	visit = func(layerName string, parent string) {
		// Record the reverse dependency link from parent to layerName.
		if parent != "" {
			requiredBy[layerName] = append(requiredBy[layerName], parent)
		}

		// Detect an active recursion cycle and emit its exact ordered CyclePath.
		if idx, inStack := visitingIdx[layerName]; inStack {
			cyclePath := append(slices.Clone(visiting[idx:]), layerName)
			cycleKey := strings.Join(cyclePath, "->")
			if !cycleReported[cycleKey] {
				cycleReported[cycleKey] = true
				plan.Blocked = true
				plan.Diagnostics = append(plan.Diagnostics, &Diagnostic{
					Severity:  DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
					Code:      DiagnosticCode_DIAGNOSTIC_CODE_DEPENDENCY_CYCLE,
					LayerName: layerName,
					CyclePath: cyclePath,
					Message:   "layer dependency cycle detected: " + strings.Join(cyclePath, " -> "),
				})
			}
			return
		}

		// Skip layers already expanded or previously reported missing.
		if visitState[layerName] != layerUnvisited {
			return
		}

		// Report missing layers and stop expanding their branch.
		layerDef, ok := p.Layers[layerName]
		if !ok {
			visitState[layerName] = layerMissing
			plan.Blocked = true
			msg := "layer " + layerName + " was not found in pinned SkiffOS sources"
			if parent != "" {
				msg = "dependency layer " + layerName + " required by " + parent + " was not found in pinned SkiffOS sources"
			}
			plan.Diagnostics = append(plan.Diagnostics, &Diagnostic{
				Severity:  DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
				Code:      DiagnosticCode_DIAGNOSTIC_CODE_MISSING_LAYER,
				LayerName: layerName,
				Message:   msg,
			})
			return
		}

		// Push layerName onto the active recursion stack and expand its effective dependencies.
		visitingIdx[layerName] = len(visiting)
		visiting = append(visiting, layerName)
		deps := computeEffectiveDeps(layerDef.Dependencies, specByName[layerName])
		directDeps[layerName] = deps
		for _, dep := range deps {
			visit(dep, layerName)
		}

		// Pop layerName and emit it immediately after its dependencies (post-order).
		visiting = visiting[:len(visiting)-1]
		delete(visitingIdx, layerName)
		visitState[layerName] = layerVisited
		expandedOrder = append(expandedOrder, layerName)
	}

	// Expand every requested layer in caller-specified order.
	for _, reqName := range requestedOrder {
		visit(reqName, "")
	}

	// Deduplicate and sort RequiredBy consumer lists deterministically.
	for name, consumers := range requiredBy {
		slices.Sort(consumers)
		requiredBy[name] = slices.Compact(consumers)
	}

	// Assemble the SkiffOS merge sequence matching scripts/enumerate_configs.sh
	// and scripts/build_configs.sh.
	var effective []*ResolvedSkiffLayer
	if p.BasePre != nil {
		effective = append(effective, makeResolvedLayer(
			p.BasePre,
			ValueOrigin_VALUE_ORIGIN_BASE_PRE,
			LayerSpec{},
			nil,
			nil,
		))
	}
	for _, layerName := range expandedOrder {
		layerDef, ok := p.Layers[layerName]
		if !ok {
			continue
		}
		origin := ValueOrigin_VALUE_ORIGIN_DEPENDENCY
		var spec LayerSpec
		if requestedSet[layerName] {
			origin = ValueOrigin_VALUE_ORIGIN_LAYER
			spec = specByName[layerName]
		}
		effective = append(effective, makeResolvedLayer(
			layerDef,
			origin,
			spec,
			directDeps[layerName],
			requiredBy[layerName],
		))
	}
	if p.RepoOverrides != nil {
		effective = append(effective, makeResolvedLayer(
			p.RepoOverrides,
			ValueOrigin_VALUE_ORIGIN_REPO_OVERRIDE,
			LayerSpec{},
			nil,
			nil,
		))
	}
	if workspaceName != "" {
		if wsLayer, ok := p.WorkspaceOverrides[workspaceName]; ok && wsLayer != nil {
			effective = append(effective, makeResolvedLayer(
				wsLayer,
				ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE,
				LayerSpec{},
				nil,
				nil,
			))
		}
	}
	if p.BasePost != nil {
		effective = append(effective, makeResolvedLayer(
			p.BasePost,
			ValueOrigin_VALUE_ORIGIN_BASE_POST,
			LayerSpec{},
			nil,
			nil,
		))
	}

	// Assign 0-based EffectiveOrder, sort diagnostics, and compute PlanDigest.
	for i, layer := range effective {
		layer.EffectiveOrder = uint32(i)
	}
	sortDiagnostics(plan.Diagnostics)
	plan.EffectiveLayers = effective
	plan.PlanDigest = computePlanDigest(requested, workspaceName, effective)
	return plan, nil
}

// PreviewLayerReorder previews moving the requested layer at fromIndex to
// toIndex, returning before/after plans and post-reorder shadowing warnings.
func (p *SkiffOSProject) PreviewLayerReorder(
	requested []LayerSpec,
	fromIndex int,
	toIndex int,
	workspaceName string,
) (*LayerReorderPreview, error) {
	// Validate indices before constructing the reordered slice.
	if fromIndex < 0 || fromIndex >= len(requested) || toIndex < 0 || toIndex >= len(requested) {
		return nil, errors.Errorf(
			"kconfig: reorder indices (%d -> %d) out of range for %d requested layers",
			fromIndex,
			toIndex,
			len(requested),
		)
	}

	// Resolve the baseline plan before reordering.
	before, err := p.ResolveLayers(requested, workspaceName)
	if err != nil {
		return nil, err
	}

	// Construct the reordered requested slice without mutating the caller's slice.
	reordered := slices.Clone(requested)
	moved := reordered[fromIndex]
	reordered = slices.Delete(reordered, fromIndex, fromIndex+1)
	reordered = slices.Insert(reordered, toIndex, moved)

	// Resolve the reordered plan and compute shadowing previews for Buildroot and Linux.
	after, err := p.ResolveLayers(reordered, workspaceName)
	if err != nil {
		return nil, err
	}
	_, _, _, brDiags := MergeFragments(
		KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		after.BuildFragmentLayers(KconfigDomain_KCONFIG_DOMAIN_BUILDROOT),
	)
	_, _, _, linuxDiags := MergeFragments(
		KconfigDomain_KCONFIG_DOMAIN_LINUX,
		after.BuildFragmentLayers(KconfigDomain_KCONFIG_DOMAIN_LINUX),
	)

	// Compare effective layer ordering between before and after plans.
	orderChanged := !slices.Equal(effectiveLayerNames(before), effectiveLayerNames(after))
	return &LayerReorderPreview{
		Before:             before,
		After:              after,
		ReorderedSpecs:     reordered,
		OrderChanged:       orderChanged,
		BuildrootShadowing: brDiags,
		LinuxShadowing:     linuxDiags,
	}, nil
}

// PreviewLayerRemoval previews removing removeName from requested layers,
// identifying dropped dependencies and shared dependencies still retained by
// other requested layers.
func (p *SkiffOSProject) PreviewLayerRemoval(
	requested []LayerSpec,
	removeName string,
	workspaceName string,
) (*LayerRemovalPreview, error) {
	// Resolve the baseline plan before removal.
	before, err := p.ResolveLayers(requested, workspaceName)
	if err != nil {
		return nil, err
	}

	// Build the remaining requested slice excluding removeName.
	remaining := make([]LayerSpec, 0, len(requested))
	for _, spec := range requested {
		if strings.TrimSpace(spec.Name) == removeName {
			continue
		}
		remaining = append(remaining, spec)
	}

	// Resolve the plan after removal.
	after, err := p.ResolveLayers(remaining, workspaceName)
	if err != nil {
		return nil, err
	}

	// Identify dropped layers and shared dependencies retained by other layers.
	afterSet := make(map[string]bool, len(after.EffectiveLayers))
	for _, layer := range after.EffectiveLayers {
		afterSet[layer.Name] = true
	}
	var dropped []string
	var retained []string
	for _, layer := range before.EffectiveLayers {
		if !afterSet[layer.Name] {
			dropped = append(dropped, layer.Name)
			continue
		}
		if slices.Contains(layer.RequiredBy, removeName) {
			retained = append(retained, layer.Name)
		}
	}

	return &LayerRemovalPreview{
		RemovedLayer:               removeName,
		Before:                     before,
		After:                      after,
		RemainingSpecs:             remaining,
		DroppedLayers:              dropped,
		RetainedSharedDependencies: retained,
	}, nil
}

// scanConfigRoot scans "<root>/<category>/<name>" layer directories read-only.
// layerContentDirs lists subdirectories that belong to a SkiffOS layer itself
// rather than nested child config layers.
var layerContentDirs = map[string]struct{}{
	"metadata":          {},
	"buildroot":         {},
	"kernel":            {},
	"busybox":           {},
	"uboot":             {},
	"cflags":            {},
	"buildroot_ext":     {},
	"root_overlay":      {},
	"buildroot_patches": {},
	"kernel_patches":    {},
	"uboot_patches":     {},
	"hooks":             {},
	"scripts":           {},
	"resources":         {},
	"extensions":        {},
}

// resolveContainRoot resolves root to a canonical absolute path for symlink containment checks.
func resolveContainRoot(root string) (string, error) {
	// Resolve root to an absolute, symlink-free path.
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", errors.Wrapf(err, "resolve root %q", root)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", errors.Wrapf(err, "eval symlinks for root %q", root)
	}
	return filepath.Clean(realRoot), nil
}

// ensurePathWithinRoot verifies that target resolves inside realRoot after
// following symlinks, rejecting any symlink or traversal that escapes realRoot.
func ensurePathWithinRoot(realRoot, target string) (string, error) {
	// Follow symlinks on target and require it to stay inside realRoot.
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", errors.Wrapf(err, "resolve path %q within root %q", target, realRoot)
	}
	realTarget = filepath.Clean(realTarget)
	if realTarget != realRoot && !strings.HasPrefix(realTarget, realRoot+string(filepath.Separator)) {
		return "", errors.Errorf("path %q resolves outside root %q", target, realRoot)
	}
	return realTarget, nil
}

// readOptionalContainedFile reads target if it exists while rejecting symlinks
// that resolve outside realRoot.
func readOptionalContainedFile(realRoot, target string) ([]byte, bool, error) {
	// Return absent when target does not exist, otherwise verify containment and read.
	if _, err := os.Lstat(target); err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, errors.Wrapf(err, "stat %q", target)
	}
	realPath, err := ensurePathWithinRoot(realRoot, target)
	if err != nil {
		return nil, false, err
	}
	data, err := os.ReadFile(realPath)
	if err != nil {
		return nil, false, errors.Wrapf(err, "read %q", target)
	}
	return data, true, nil
}

// statOptionalContainedDir checks whether dir exists as a directory inside realRoot,
// rejecting symlinks that resolve outside realRoot.
func statOptionalContainedDir(realRoot, dir string) (string, bool, error) {
	// Return absent when dir does not exist, otherwise verify containment and directory type.
	if _, err := os.Lstat(dir); err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, errors.Wrapf(err, "stat directory %q", dir)
	}
	realDir, err := ensurePathWithinRoot(realRoot, dir)
	if err != nil {
		return "", false, err
	}
	info, err := os.Stat(realDir)
	if err != nil || !info.IsDir() {
		return "", false, nil
	}
	return realDir, true, nil
}

func scanConfigRoot(sourceRoot, configRoot string, out map[string]*SkiffLayer) error {
	// Resolve the canonical containment root before reading category directories.
	realRoot, err := resolveContainRoot(configRoot)
	if err != nil {
		return err
	}
	categories, err := os.ReadDir(realRoot)
	if err != nil {
		return errors.Wrapf(err, "read config root %q", configRoot)
	}

	// Walk each category tree recursively so both 2-level (cat/name) and nested
	// (cat/sub/name) SkiffOS config layers are discovered.
	for _, cat := range categories {
		if strings.HasPrefix(cat.Name(), ".") {
			continue
		}
		catDir := filepath.Join(configRoot, cat.Name())
		if cat.Type()&os.ModeSymlink != 0 {
			if _, err := ensurePathWithinRoot(realRoot, catDir); err != nil {
				return err
			}
			continue
		}
		if !cat.IsDir() {
			continue
		}
		ancestors := map[string]struct{}{realRoot: {}}
		if err := scanConfigSubtree(sourceRoot, realRoot, catDir, cat.Name(), 1, ancestors, out); err != nil {
			return err
		}
	}
	return nil
}

// scanConfigSubtree recursively scans dir under a SkiffOS configs/ category,
// recording every directory at depth >= 2 that carries layer content markers
// (or is a leaf depth-2 layer) while continuing into nested non-content subdirs.
func scanConfigSubtree(
	sourceRoot string,
	realRoot string,
	dir string,
	relPrefix string,
	depth int,
	ancestors map[string]struct{},
	out map[string]*SkiffLayer,
) error {
	// Verify dir stays within realRoot and stop if a symlink cycles back to an ancestor.
	realDir, err := ensurePathWithinRoot(realRoot, dir)
	if err != nil {
		return err
	}
	if _, seen := ancestors[realDir]; seen {
		return nil
	}
	ancestors[realDir] = struct{}{}
	defer delete(ancestors, realDir)

	// Inspect child entries to separate layer content markers from nested layers.
	hasMarker, subDirs, err := classifyConfigEntries(realRoot, dir)
	if err != nil {
		return err
	}

	// Record this directory as a layer when it is at depth >= 2 and either carries
	// layer markers or is a leaf depth-2 directory with no nested sublayers.
	if depth >= 2 && (hasMarker || (depth == 2 && len(subDirs) == 0)) {
		if _, exists := out[relPrefix]; !exists {
			layer, scanErr := scanLayerDirWithRoot(sourceRoot, realRoot, dir, relPrefix)
			if scanErr != nil {
				return scanErr
			}
			out[relPrefix] = layer
		}
	}

	// Recurse into non-content subdirectories to discover nested SkiffOS layers.
	for _, sub := range subDirs {
		subDir := filepath.Join(dir, sub.Name())
		subName := relPrefix + "/" + sub.Name()
		if err := scanConfigSubtree(sourceRoot, realRoot, subDir, subName, depth+1, ancestors, out); err != nil {
			return err
		}
	}
	return nil
}

// scanOptionalStage scans dir when it exists as a directory, returning nil otherwise.
func scanOptionalStage(sourceRoot, dir, name string) (*SkiffLayer, error) {
	// Confirm the optional stage directory stays inside sourceRoot before scanning.
	realRoot, err := resolveContainRoot(sourceRoot)
	if err != nil {
		return nil, err
	}
	_, ok, err := statOptionalContainedDir(realRoot, dir)
	if err != nil || !ok {
		return nil, err
	}
	return scanLayerDirWithRoot(sourceRoot, realRoot, dir, name)
}

// scanLayerDir reads metadata, domain fragments, and external/overlay markers
// from one read-only SkiffOS layer directory contained under sourceRoot.
func scanLayerDir(sourceRoot, layerDir, layerName string) (*SkiffLayer, error) {
	// Resolve sourceRoot once and delegate to the contained layer scanner.
	realRoot, err := resolveContainRoot(sourceRoot)
	if err != nil {
		return nil, err
	}
	return scanLayerDirWithRoot(sourceRoot, realRoot, layerDir, layerName)
}

// scanLayerDirWithRoot reads metadata, domain fragments, and external/overlay
// markers from layerDir while enforcing that every read stays inside realRoot.
func scanLayerDirWithRoot(sourceRoot, realRoot, layerDir, layerName string) (*SkiffLayer, error) {
	// Confirm the layer directory itself stays within realRoot.
	if _, err := ensurePathWithinRoot(realRoot, layerDir); err != nil {
		return nil, err
	}

	// Normalize the layer's subpath relative to sourceRoot when inside it.
	subpath := layerName
	if rel, relErr := filepath.Rel(sourceRoot, layerDir); relErr == nil {
		clean := path.Clean(filepath.ToSlash(rel))
		if clean != ".." && !strings.HasPrefix(clean, "../") {
			subpath = clean
		}
	}

	// Read optional metadata/description and metadata/dependencies files within realRoot.
	layer := &SkiffLayer{
		Name:    layerName,
		Dir:     layerDir,
		Subpath: subpath,
	}
	if descBytes, ok, err := readOptionalContainedFile(realRoot, filepath.Join(layerDir, "metadata", "description")); err != nil {
		return nil, err
	} else if ok {
		layer.Description = strings.TrimSpace(string(descBytes))
	}
	if depBytes, ok, err := readOptionalContainedFile(realRoot, filepath.Join(layerDir, "metadata", "dependencies")); err != nil {
		return nil, err
	} else if ok {
		layer.Dependencies = parseDependenciesFile(string(depBytes))
	}

	// Read sorted Kconfig fragments for Buildroot, Linux kernel, BusyBox, and U-Boot.
	var err error
	if layer.BuildrootFragments, err = scanFragmentDir(realRoot, filepath.Join(layerDir, "buildroot"), "buildroot"); err != nil {
		return nil, err
	}
	if layer.KernelFragments, err = scanFragmentDir(realRoot, filepath.Join(layerDir, "kernel"), "kernel"); err != nil {
		return nil, err
	}
	if layer.BusyboxFragments, err = scanFragmentDir(realRoot, filepath.Join(layerDir, "busybox"), "busybox"); err != nil {
		return nil, err
	}
	if layer.UbootFragments, err = scanFragmentDir(realRoot, filepath.Join(layerDir, "uboot"), "uboot"); err != nil {
		return nil, err
	}
	if layer.Cflags, err = scanCflagsDir(realRoot, filepath.Join(layerDir, "cflags")); err != nil {
		return nil, err
	}

	// Detect optional buildroot_ext/ and root_overlay/ directories within realRoot.
	extDir := filepath.Join(layerDir, "buildroot_ext")
	if _, ok, statErr := statOptionalContainedDir(realRoot, extDir); statErr != nil {
		return nil, statErr
	} else if ok {
		layer.BuildrootExtDir = extDir
		layer.HasBuildrootExt = true
	}
	overlayDir := filepath.Join(layerDir, "root_overlay")
	if _, ok, statErr := statOptionalContainedDir(realRoot, overlayDir); statErr != nil {
		return nil, statErr
	} else if ok {
		layer.RootOverlayDir = overlayDir
		layer.HasRootOverlay = true
	}

	// Detect optional Buildroot, kernel, and U-Boot patch directories within realRoot.
	brPatchDir := filepath.Join(layerDir, "buildroot_patches")
	if _, ok, statErr := statOptionalContainedDir(realRoot, brPatchDir); statErr != nil {
		return nil, statErr
	} else if ok {
		layer.BuildrootPatchesDir = brPatchDir
	}
	kernPatchDir := filepath.Join(layerDir, "kernel_patches")
	if _, ok, statErr := statOptionalContainedDir(realRoot, kernPatchDir); statErr != nil {
		return nil, statErr
	} else if ok {
		layer.KernelPatchesDir = kernPatchDir
	}
	ubootPatchDir := filepath.Join(layerDir, "uboot_patches")
	if _, ok, statErr := statOptionalContainedDir(realRoot, ubootPatchDir); statErr != nil {
		return nil, statErr
	} else if ok {
		layer.UbootPatchesDir = ubootPatchDir
	}

	return layer, nil
}

// scanCflagsDir reads non-hidden regular files under cflags/ in lexical order,
// stripping comment lines and joining each file's lines with spaces matching
// SkiffOS scripts/build_configs.sh.
func scanCflagsDir(realRoot, dir string) ([]string, error) {
	// Return nil when the optional cflags directory does not exist.
	realDir, ok, err := statOptionalContainedDir(realRoot, dir)
	if err != nil || !ok {
		return nil, err
	}

	// Read sorted entries and strip leading comment lines like build_configs.sh.
	entries, err := os.ReadDir(realDir)
	if err != nil {
		return nil, errors.Wrapf(err, "read cflags directory %q", dir)
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		filePath := filepath.Join(dir, entry.Name())
		realFile, err := ensurePathWithinRoot(realRoot, filePath)
		if err != nil {
			return nil, err
		}
		data, readErr := os.ReadFile(realFile)
		if readErr != nil {
			return nil, errors.Wrapf(readErr, "read cflags file %q", filePath)
		}
		var sb strings.Builder
		for rawLine := range strings.Lines(string(data)) {
			trimmed := strings.TrimLeft(rawLine, " \t")
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			line := strings.ReplaceAll(rawLine, "\r\n", "\n")
			line = strings.ReplaceAll(line, "\n", " ")
			sb.WriteString(line)
		}
		if strings.TrimSpace(sb.String()) != "" {
			out = append(out, sb.String())
		}
	}
	return out, nil
}

// scanFragmentDir reads all non-hidden regular files in dir in sorted order.
func scanFragmentDir(realRoot, dir, relPrefix string) ([]FragmentFile, error) {
	// Return nil when the optional domain directory does not exist.
	realDir, ok, err := statOptionalContainedDir(realRoot, dir)
	if err != nil || !ok {
		return nil, err
	}

	// Read directory entries in deterministic lexical order.
	entries, err := os.ReadDir(realDir)
	if err != nil {
		return nil, errors.Wrapf(err, "read fragment directory %q", dir)
	}
	var files []FragmentFile
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		filePath := filepath.Join(dir, entry.Name())
		realFile, err := ensurePathWithinRoot(realRoot, filePath)
		if err != nil {
			return nil, err
		}
		data, readErr := os.ReadFile(realFile)
		if readErr != nil {
			return nil, errors.Wrapf(readErr, "read fragment file %q", filePath)
		}
		files = append(files, FragmentFile{
			RelPath: path.Join(relPrefix, entry.Name()),
			Content: string(data),
		})
	}
	return files, nil
}

// parseDependenciesFile parses SkiffOS metadata/dependencies entries while
// ignoring blank lines and comments and preserving first-seen order.
func parseDependenciesFile(content string) []string {
	// Scan each line, stripping comments and splitting whitespace-delimited names.
	seen := make(map[string]bool)
	var deps []string
	for rawLine := range strings.SplitSeq(content, "\n") {
		line := rawLine
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		for field := range strings.FieldsSeq(line) {
			if seen[field] {
				continue
			}
			seen[field] = true
			deps = append(deps, field)
		}
	}
	return deps
}

// computeEffectiveDeps applies LayerSpec dependency additions and removals on
// top of metadata/dependencies in deterministic order.
func computeEffectiveDeps(baseDeps []string, spec LayerSpec) []string {
	// Build the suppression set from RemovedDependencies.
	removed := make(map[string]bool, len(spec.RemovedDependencies))
	for _, dep := range spec.RemovedDependencies {
		trimmed := strings.TrimSpace(dep)
		if trimmed != "" {
			removed[trimmed] = true
		}
	}

	// Keep non-removed base dependencies and append explicit additions.
	seen := make(map[string]bool, len(baseDeps)+len(spec.AddedDependencies))
	var out []string
	for _, dep := range baseDeps {
		if removed[dep] || seen[dep] {
			continue
		}
		seen[dep] = true
		out = append(out, dep)
	}
	for _, dep := range spec.AddedDependencies {
		trimmed := strings.TrimSpace(dep)
		if trimmed == "" || removed[trimmed] || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

// findStringOverlap returns sorted deduplicated values present in both a and b.
func findStringOverlap(a, b []string) []string {
	// Skip scanning when either slice is empty.
	if len(a) == 0 || len(b) == 0 {
		return nil
	}

	// Build a lookup set from b and collect trimmed values from a present in it.
	bSet := make(map[string]bool, len(b))
	for _, item := range b {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			bSet[trimmed] = true
		}
	}
	var overlaps []string
	for _, item := range a {
		trimmed := strings.TrimSpace(item)
		if trimmed != "" && bSet[trimmed] {
			overlaps = append(overlaps, trimmed)
		}
	}
	slices.Sort(overlaps)
	return slices.Compact(overlaps)
}

// makeResolvedLayer constructs a ResolvedSkiffLayer from a scanned SkiffLayer
// and optional user LayerSpec pin metadata.
func makeResolvedLayer(
	layer *SkiffLayer,
	origin ValueOrigin,
	spec LayerSpec,
	directDeps []string,
	requiredBy []string,
) *ResolvedSkiffLayer {
	// Prefer explicit spec subpath when provided, otherwise use scanned subpath.
	subpath := layer.Subpath
	if spec.Subpath != "" {
		subpath = spec.Subpath
	}

	// Copy layer metadata and fragment inventories into the resolved entry.
	return &ResolvedSkiffLayer{
		Name:                layer.Name,
		Origin:              origin,
		Dir:                 layer.Dir,
		SourceObjectKey:     spec.SourceObjectKey,
		SourceRevision:      spec.SourceRevision,
		Subpath:             subpath,
		Description:         layer.Description,
		DirectDependencies:  slices.Clone(directDeps),
		RequiredBy:          slices.Clone(requiredBy),
		BuildrootFragments:  slices.Clone(layer.BuildrootFragments),
		KernelFragments:     slices.Clone(layer.KernelFragments),
		BusyboxFragments:    slices.Clone(layer.BusyboxFragments),
		UbootFragments:      slices.Clone(layer.UbootFragments),
		Cflags:              slices.Clone(layer.Cflags),
		BuildrootExtDir:     layer.BuildrootExtDir,
		HasBuildrootExt:     layer.HasBuildrootExt,
		BuildrootPatchesDir: layer.BuildrootPatchesDir,
		KernelPatchesDir:    layer.KernelPatchesDir,
		UbootPatchesDir:     layer.UbootPatchesDir,
		RootOverlayDir:      layer.RootOverlayDir,
		HasRootOverlay:      layer.HasRootOverlay,
	}
}

// layerDomainFiles selects the fragment file slice for domain from layer.
func layerDomainFiles(layer *ResolvedSkiffLayer, domain KconfigDomain) []FragmentFile {
	switch domain {
	case KconfigDomain_KCONFIG_DOMAIN_BUILDROOT:
		return layer.BuildrootFragments
	case KconfigDomain_KCONFIG_DOMAIN_LINUX:
		return layer.KernelFragments
	case KconfigDomain_KCONFIG_DOMAIN_BUSYBOX:
		return layer.BusyboxFragments
	case KconfigDomain_KCONFIG_DOMAIN_UBOOT:
		return layer.UbootFragments
	default:
		return nil
	}
}

// effectiveLayerNames extracts the ordered layer names from plan.
func effectiveLayerNames(plan *ResolvedSkiffPlan) []string {
	if plan == nil {
		return nil
	}
	names := make([]string, len(plan.EffectiveLayers))
	for i, layer := range plan.EffectiveLayers {
		names[i] = layer.Name
	}
	return names
}

// computePlanDigest computes a deterministic SHA-256 hex digest over pinned
// request specs, workspace name, effective layer order, and fragment contents.
func computePlanDigest(
	requested []LayerSpec,
	workspaceName string,
	effective []*ResolvedSkiffLayer,
) string {
	// Encode workspace name and requested layer pins.
	var b strings.Builder
	b.WriteString("workspace:")
	b.WriteString(workspaceName)
	b.WriteByte('\n')
	for _, spec := range requested {
		b.WriteString("req:")
		b.WriteString(spec.Name)
		b.WriteByte('|')
		b.WriteString(spec.SourceObjectKey)
		b.WriteByte('|')
		b.WriteString(spec.SourceRevision)
		b.WriteByte('|')
		b.WriteString(spec.Subpath)
		b.WriteByte('|')
		b.WriteString(strings.Join(spec.AddedDependencies, ","))
		b.WriteByte('|')
		b.WriteString(strings.Join(spec.RemovedDependencies, ","))
		b.WriteByte('\n')
	}

	// Encode each effective layer, its dependency links, and fragment digests.
	for _, layer := range effective {
		b.WriteString("eff:")
		b.WriteString(strconv.FormatUint(uint64(layer.EffectiveOrder), 10))
		b.WriteByte('|')
		b.WriteString(layer.Name)
		b.WriteByte('|')
		b.WriteString(layer.Origin.String())
		b.WriteByte('|')
		b.WriteString(layer.SourceObjectKey)
		b.WriteByte('|')
		b.WriteString(layer.SourceRevision)
		b.WriteByte('|')
		b.WriteString(layer.Subpath)
		b.WriteByte('|')
		b.WriteString(strings.Join(layer.DirectDependencies, ","))
		b.WriteByte('|')
		b.WriteString(strings.Join(layer.RequiredBy, ","))
		b.WriteByte('\n')
		writeFragmentDigests(&b, "br", layer.BuildrootFragments)
		writeFragmentDigests(&b, "kr", layer.KernelFragments)
		writeFragmentDigests(&b, "bb", layer.BusyboxFragments)
		writeFragmentDigests(&b, "ub", layer.UbootFragments)
	}
	return DigestString(b.String())
}

// writeFragmentDigests appends deterministic per-file content digests to b.
func writeFragmentDigests(b *strings.Builder, tag string, files []FragmentFile) {
	for _, f := range files {
		b.WriteString(tag)
		b.WriteByte(':')
		b.WriteString(f.RelPath)
		b.WriteByte('=')
		b.WriteString(DigestString(f.Content))
		b.WriteByte('\n')
	}
}

// classifyConfigEntries reads dir and separates layer content markers from
// nested subdirectories while enforcing that symlinks remain under realRoot.
func classifyConfigEntries(realRoot, dir string) (bool, []os.DirEntry, error) {
	// Read directory entries before classifying them.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, nil, errors.Wrapf(err, "read config category %q", dir)
	}

	// Separate layer marker directories from nested layer candidates.
	hasMarker := false
	var subDirs []os.DirEntry
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		entryPath := filepath.Join(dir, entry.Name())
		if entry.Type()&os.ModeSymlink != 0 {
			if _, err := ensurePathWithinRoot(realRoot, entryPath); err != nil {
				return false, nil, err
			}
			info, statErr := os.Stat(entryPath)
			if statErr != nil || !info.IsDir() {
				continue
			}
			if _, isContent := layerContentDirs[entry.Name()]; isContent {
				hasMarker = true
				continue
			}
			subDirs = append(subDirs, entry)
			continue
		}
		if !entry.IsDir() {
			continue
		}
		if _, isContent := layerContentDirs[entry.Name()]; isContent {
			hasMarker = true
			continue
		}
		subDirs = append(subDirs, entry)
	}
	return hasMarker, subDirs, nil
}
