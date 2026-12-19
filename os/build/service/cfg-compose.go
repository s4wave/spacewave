package os_build_service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/pkg/errors"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_git "github.com/s4wave/spacewave/db/git/unixfs"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	"github.com/s4wave/spacewave/db/world"
	os_build "github.com/s4wave/spacewave/os/build"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

const (
	// sandboxSkiffOSRoot is the read-only sandbox mount path for the primary SkiffOS source.
	sandboxSkiffOSRoot = "/tmp/in/skiffos"
	// sandboxBuildOutDir is the writable Buildroot O= directory inside the sandbox.
	sandboxBuildOutDir = "/tmp/work/out"
	// sandboxCcacheDir is the writable isolated ccache directory inside the sandbox.
	sandboxCcacheDir = "/tmp/work/ccache"
	// sandboxLinuxFragmentPath is the sandbox path for merged SkiffOS kernel fragments.
	sandboxLinuxFragmentPath = "/tmp/in/cfg/linux.fragment"
	// sandboxHooksPrefix is the sandbox directory for rewritten .config_skiffos hook scripts.
	sandboxHooksPrefix = "/tmp/in/cfg/skiffos-hooks"
)

// composedConfig holds the unified /tmp/in/cfg input tree (buildroot.config,
// optional linux.fragment or full linux.config, rewritten .config_skiffos
// hooks, and preserved overrides) plus sandbox BR2_EXTERNAL mount paths shared
// identically by preview (showinfo.go) and execution (os/build/plan.go and
// os/build/graph-plan.go).
type composedConfig struct {
	input         ResolvedInput
	externalPaths []string
	targetOpt     string
}

// composeWorkspaceConfig synthesizes the unified "cfg" input (/tmp/in/cfg)
// matching os/build/plan.go and os/build/graph-plan.go from the saved
// SkiffOSWorkspace and its verified pinned Space World sources.
func composeWorkspaceConfig(
	ctx context.Context,
	parentWS world.WorldState,
	wsKey string,
	ws *os_workspace.SkiffOSWorkspace,
	sources []ResolvedInput,
) (*composedConfig, bool, error) {
	// Locate any verified pinned SkiffOS source tree to run 6-stage layer composition.
	var skiffSrc *ResolvedInput
	for i := range sources {
		if sources[i].Name == "skiffos" {
			skiffSrc = &sources[i]
			break
		}
	}

	// Compose Buildroot/Linux configs, hooks, and BR2_EXTERNAL dirs from SkiffOS layers when present.
	var brText, lxFragment, lxFull, targetOpt string
	var externalPaths []string
	var stagedHooks map[string]*fstest.MapFile
	if skiffSrc != nil {
		res, err := composeFromSkiffOSSource(ctx, parentWS, ws, *skiffSrc, sources)
		if err != nil {
			return nil, false, err
		}
		brText = res.brText
		lxFragment = res.lxFragment
		lxFull = res.lxFull
		externalPaths = res.externalPaths
		targetOpt = res.targetOpt
		stagedHooks = res.stagedHooks
	} else {
		brText, lxFragment, lxFull = extractStandaloneConfigs(ws)
		if strings.TrimSpace(brText) != "" {
			hostPrefix := inferSkiffOSHostPrefix(brText)
			rewritten, err := rewriteComposedBuildrootConfig(
				brText,
				hostPrefix,
				"",
				nil,
				nil,
				strings.TrimSpace(lxFragment) != "",
				nil,
			)
			if err != nil {
				return nil, false, err
			}
			brText = rewritten
		}
	}

	// Build the deterministic cfg MapFS with buildroot.config, optional
	// linux.fragment / linux.config, rewritten hooks, and override fragments.
	mfs := make(fstest.MapFS)
	if strings.TrimSpace(brText) != "" {
		mfs["buildroot.config"] = &fstest.MapFile{
			Data: ensureTrailingNewline(brText),
			Mode: 0o644,
		}
	}
	if strings.TrimSpace(lxFragment) != "" {
		mfs["linux.fragment"] = &fstest.MapFile{
			Data: ensureTrailingNewline(lxFragment),
			Mode: 0o644,
		}
	}
	if strings.TrimSpace(lxFull) != "" {
		mfs["linux.config"] = &fstest.MapFile{
			Data: ensureTrailingNewline(lxFull),
			Mode: 0o644,
		}
	}
	for hookRel, hookFile := range stagedHooks {
		addMapFSParentDirs(mfs, hookRel)
		mfs[hookRel] = hookFile
	}
	extStandalone := appendOverrideFragmentsToCfg(mfs, ws.GetOverrideFragments())
	if extStandalone {
		externalPaths = append(externalPaths, "/tmp/in/cfg/external")
	}
	if len(mfs) == 0 {
		return nil, false, nil
	}

	// Compute a deterministic SHA-256 digest over all cfg files and BR2_EXTERNAL paths.
	digest := digestCfgMapFS(mfs, externalPaths)
	return &composedConfig{
		input: ResolvedInput{
			Name:       "cfg",
			SourceKey:  wsKey + "/cfg",
			Kind:       sourceKindOverrides,
			Pin:        digest,
			OverrideFS: mfs,
		},
		externalPaths: externalPaths,
		targetOpt:     targetOpt,
	}, true, nil
}

// skiffComposeResult holds the merged config texts, rewritten hook scripts,
// and sandbox external paths derived from a pinned SkiffOS source tree.
type skiffComposeResult struct {
	brText        string
	lxFragment    string
	lxFull        string
	externalPaths []string
	targetOpt     string
	stagedHooks   map[string]*fstest.MapFile
}

// composedSourceMount maps an ephemeral host checkout directory to its
// corresponding read-only sandbox mount prefix under /tmp/in/<name> and holds
// any validated root_overlay/ absolute guest symlinks captured during checkout.
type composedSourceMount struct {
	hostDir     string
	mountPrefix string
	capturedAbs map[string]string
}

// composeFromSkiffOSSource checks out the verified Space World SkiffOS source
// and every distinct extra layer source into ephemeral read-only scratch
// directories, expands layers via os_kconfig (identical to authoring), merges
// Buildroot/Linux fragments with saved workspace overrides, and maps layer
// buildroot_ext paths into their /tmp/in/<name>/... mount paths.
func composeFromSkiffOSSource(
	ctx context.Context,
	parentWS world.WorldState,
	ws *os_workspace.SkiffOSWorkspace,
	skiffSrc ResolvedInput,
	sources []ResolvedInput,
) (*skiffComposeResult, error) {
	// Export the verified pinned SkiffOS World object into an ephemeral temp dir.
	tmpRoot, err := os.MkdirTemp("", "sw-os-build-cfg-*")
	if err != nil {
		return nil, errors.Wrap(err, "create ephemeral skiffos compose dir")
	}
	defer func() { _ = os.RemoveAll(tmpRoot) }()
	skiffDir := filepath.Join(tmpRoot, "skiffos")
	if err := os.MkdirAll(skiffDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create ephemeral skiffos checkout dir")
	}
	skiffCapturedAbs, err := checkoutResolvedSourceToTemp(ctx, parentWS, skiffSrc, skiffDir)
	if err != nil {
		return nil, errors.Wrap(err, "checkout pinned skiffos source for cfg composition")
	}
	mounts := []composedSourceMount{{
		hostDir:     skiffDir,
		mountPrefix: "/tmp/in/" + skiffSrc.Name,
		capturedAbs: skiffCapturedAbs,
	}}

	// Export each distinct verified extra layer source in workspace layer order.
	extraSources := collectExtraLayerSources(ws, skiffSrc.SourceKey, sources)
	extraRoots := make([]string, 0, len(extraSources))
	for i, extraSrc := range extraSources {
		extraDir := filepath.Join(tmpRoot, "extra-"+strconv.Itoa(i))
		if err := os.MkdirAll(extraDir, 0o755); err != nil {
			return nil, errors.Wrapf(err, "create ephemeral extra layer dir %q", extraSrc.Name)
		}
		extraCapturedAbs, err := checkoutResolvedSourceToTemp(ctx, parentWS, extraSrc, extraDir)
		if err != nil {
			return nil, errors.Wrapf(err, "checkout pinned extra layer source %q for cfg composition", extraSrc.Name)
		}
		extraRoots = append(extraRoots, extraDir)
		mounts = append(mounts, composedSourceMount{
			hostDir:     extraDir,
			mountPrefix: "/tmp/in/" + extraSrc.Name,
			capturedAbs: extraCapturedAbs,
		})
	}

	// Load the SkiffOS project with extra config roots and expand requested board + layers.
	proj, err := os_kconfig.LoadSkiffOSProject(skiffDir, extraRoots)
	if err != nil {
		if len(extraRoots) > 0 {
			return nil, errors.Wrap(os_build.ErrInvalidSpec, err.Error())
		}
		// Standalone Buildroot trees without SkiffOS configs/ fall back to direct overrides.
		brText, lxFragment, lxFull := extractStandaloneConfigs(ws)
		if strings.TrimSpace(brText) != "" {
			hostPrefix := inferSkiffOSHostPrefix(brText)
			rewritten, rwErr := rewriteComposedBuildrootConfig(brText, hostPrefix, tmpRoot, nil, nil, strings.TrimSpace(lxFragment) != "", nil)
			if rwErr != nil {
				return nil, rwErr
			}
			brText = rewritten
		}
		return &skiffComposeResult{brText: brText, lxFragment: lxFragment, lxFull: lxFull}, nil
	}
	layerSpecs := buildRequestedLayerSpecs(ws)
	if len(layerSpecs) == 0 {
		brText, lxFragment, lxFull := extractStandaloneConfigs(ws)
		if strings.TrimSpace(brText) != "" {
			hostPrefix := inferSkiffOSHostPrefix(brText)
			rewritten, rwErr := rewriteComposedBuildrootConfig(brText, hostPrefix, tmpRoot, nil, nil, strings.TrimSpace(lxFragment) != "", nil)
			if rwErr != nil {
				return nil, rwErr
			}
			brText = rewritten
		}
		return &skiffComposeResult{brText: brText, lxFragment: lxFragment, lxFull: lxFull}, nil
	}
	plan, err := proj.ResolveLayers(layerSpecs, strings.TrimSpace(ws.GetSkiffWorkspaceName()))
	if err != nil {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, err.Error())
	}
	if plan.Blocked {
		return nil, errors.Wrapf(os_build.ErrInvalidSpec, "skiffos layer resolution blocked: %s", firstBlockingDiagnostic(plan.Diagnostics))
	}

	// Merge 6-stage Buildroot and Linux layer fragments with saved workspace overrides.
	brLayers := plan.BuildFragmentLayers(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT)
	brOverride, lxFragOverride, lxFullOverride := extractStandaloneConfigs(ws)
	if strings.TrimSpace(brOverride) != "" {
		brLayers = append(brLayers, &os_kconfig.FragmentLayer{
			Name:   "workspace-override",
			Origin: os_kconfig.ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE,
			Files:  []os_kconfig.FragmentFile{{RelPath: "buildroot/override", Content: brOverride}},
		})
	}
	_, _, mergedBR, _ := os_kconfig.MergeFragments(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, brLayers)

	// Merge 6-stage Linux kernel fragments into linux.fragment so SkiffOS defconfig stays intact.
	lxLayers := plan.BuildFragmentLayers(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX)
	if strings.TrimSpace(lxFragOverride) != "" {
		lxLayers = append(lxLayers, &os_kconfig.FragmentLayer{
			Name:   "workspace-override",
			Origin: os_kconfig.ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE,
			Files:  []os_kconfig.FragmentFile{{RelPath: "kernel/override", Content: lxFragOverride}},
		})
	}
	var mergedLXFragment string
	if len(lxLayers) > 0 {
		_, _, mergedLXFragment, _ = os_kconfig.MergeFragments(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, lxLayers)
	}

	// Map discovered buildroot_ext, buildroot_patches, and root_overlay dirs into /tmp/in/<name>/... mounts.
	extPaths, err := mapHostDirsToSandbox("buildroot_ext", plan.BuildrootExternalDirs(), mounts)
	if err != nil {
		return nil, err
	}
	patchPaths, err := mapHostDirsToSandbox("buildroot_patches", plan.BuildrootPatchesDirs(), mounts)
	if err != nil {
		return nil, err
	}
	overlayPaths, err := mapHostDirsToSandbox("root_overlay", plan.RootOverlayDirs(), mounts)
	if err != nil {
		return nil, err
	}

	// Collect validated absolute guest symlinks only from selected root_overlay
	// directories in effective layer order and stage a Buildroot post-build replay hook.
	selectedOverlayAbs, err := collectSelectedOverlayAbsoluteSymlinks(plan.RootOverlayDirs(), mounts)
	if err != nil {
		return nil, err
	}

	// Rewrite any checked-out workspaces/.config_skiffos hook scripts and buildroot.config paths.
	cfgSkiffDir := filepath.Join(skiffDir, "workspaces", ".config_skiffos")
	stagedHooks, hookHostPrefix, err := stageRewrittenSkiffOSHooks(cfgSkiffDir, inferSkiffOSHostPrefix(mergedBR), tmpRoot)
	if err != nil {
		return nil, err
	}
	if len(selectedOverlayAbs) > 0 {
		if stagedHooks == nil {
			stagedHooks = make(map[string]*fstest.MapFile, 1)
		}
		stagedHooks["skiffos-hooks/apply_overlay_symlinks.sh"] = &fstest.MapFile{
			Data: []byte(renderOverlaySymlinksHookScript(selectedOverlayAbs)),
			Mode: 0o755,
		}
	}
	hostPrefix := inferSkiffOSHostPrefix(mergedBR)
	if hostPrefix == "" {
		hostPrefix = hookHostPrefix
	}
	if strings.TrimSpace(mergedBR) != "" || len(selectedOverlayAbs) > 0 {
		rewrittenBR, rwErr := rewriteComposedBuildrootConfig(
			mergedBR,
			hostPrefix,
			tmpRoot,
			patchPaths,
			overlayPaths,
			strings.TrimSpace(mergedLXFragment) != "",
			stagedHooks,
		)
		if rwErr != nil {
			return nil, rwErr
		}
		mergedBR = rewrittenBR
	}
	return &skiffComposeResult{
		brText:        mergedBR,
		lxFragment:    mergedLXFragment,
		lxFull:        lxFullOverride,
		externalPaths: extPaths,
		targetOpt:     plan.TargetOptimizationFlags(),
		stagedHooks:   stagedHooks,
	}, nil
}

// collectExtraLayerSources returns distinct verified non-primary layer sources
// referenced by ws.Layers in workspace layer order, matching authoring bridge
// extra config root precedence.
func collectExtraLayerSources(
	ws *os_workspace.SkiffOSWorkspace,
	primaryKey string,
	sources []ResolvedInput,
) []ResolvedInput {
	// Index verified Space World sources by canonical object key.
	byKey := make(map[string]ResolvedInput, len(sources))
	for _, src := range sources {
		if src.SourceKey != "" {
			byKey[src.SourceKey] = src
		}
	}

	// Collect each unique non-primary layer source in first-seen layer order.
	seen := map[string]struct{}{primaryKey: {}}
	var extras []ResolvedInput
	for _, layer := range ws.GetLayers() {
		key := strings.TrimSpace(layer.GetSourceObjectKey())
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		src, ok := byKey[key]
		if !ok {
			continue
		}
		seen[key] = struct{}{}
		extras = append(extras, src)
	}
	return extras
}

// mapHostDirsToSandbox translates every host layer directory in hostDirs into
// its corresponding /tmp/in/<name>/... sandbox mount path, failing closed on
// any unmapped directory.
func mapHostDirsToSandbox(label string, hostDirs []string, mounts []composedSourceMount) ([]string, error) {
	// Translate each directory while preserving effective layer order.
	out := make([]string, 0, len(hostDirs))
	for _, hostDir := range hostDirs {
		sandboxPath, ok := mapHostExtDirToSandbox(hostDir, mounts)
		if !ok {
			return nil, errors.Wrapf(os_build.ErrInvalidSpec, "unmapped %s directory %q", label, hostDir)
		}
		out = append(out, sandboxPath)
	}
	return out, nil
}

// mapHostExtDirToSandbox translates an ephemeral host layer directory path into
// its corresponding /tmp/in/<name>/... sandbox mount path.
func mapHostExtDirToSandbox(hostExtDir string, mounts []composedSourceMount) (string, bool) {
	// Match hostExtDir against each checked-out source root in mount order.
	for _, m := range mounts {
		rel, err := filepath.Rel(m.hostDir, hostExtDir)
		if err != nil {
			continue
		}
		slashRel := filepath.ToSlash(rel)
		if slashRel == "." || slashRel == ".." || strings.HasPrefix(slashRel, "../") {
			continue
		}
		return m.mountPrefix + "/" + slashRel, true
	}
	return "", false
}

// buildRequestedLayerSpecs converts ws.Board and ws.Layers into deduplicated
// os_kconfig.LayerSpec entries in exact SkiffOS precedence order.
func buildRequestedLayerSpecs(ws *os_workspace.SkiffOSWorkspace) []os_kconfig.LayerSpec {
	// Include ws.Board first unless already explicitly listed in ws.Layers.
	seen := make(map[string]struct{}, len(ws.GetLayers())+1)
	specs := make([]os_kconfig.LayerSpec, 0, len(ws.GetLayers())+1)
	if board := strings.TrimSpace(ws.GetBoard()); board != "" {
		hasBoard := false
		for _, l := range ws.GetLayers() {
			if strings.TrimSpace(l.GetName()) == board {
				hasBoard = true
				break
			}
		}
		if !hasBoard {
			seen[board] = struct{}{}
			specs = append(specs, os_kconfig.LayerSpec{Name: board})
		}
	}

	// Append every configured layer with its dependency overrides and source pins.
	for _, l := range ws.GetLayers() {
		name := strings.TrimSpace(l.GetName())
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		specs = append(specs, os_kconfig.LayerSpec{
			Name:                name,
			AddedDependencies:   slices.Clone(l.GetAddedDependencies()),
			RemovedDependencies: slices.Clone(l.GetRemovedDependencies()),
			SourceObjectKey:     strings.TrimSpace(l.GetSourceObjectKey()),
			SourceRevision:      strings.TrimSpace(l.GetSourceRevision()),
			Subpath:             strings.TrimSpace(l.GetSubpath()),
		})
	}
	return specs
}

// extractStandaloneConfigs reads Buildroot config, Linux kernel fragment
// overrides (kernel/override), and full custom Linux configs (linux.config)
// from ws.OverrideFragments using the exact fragment paths authoring saves.
func extractStandaloneConfigs(ws *os_workspace.SkiffOSWorkspace) (string, string, string) {
	// Partition Buildroot overrides, kernel fragments, and full custom linux.config files.
	var brParts, lxFragParts, lxFullParts []string
	for _, f := range ws.GetOverrideFragments() {
		p := strings.TrimPrefix(strings.TrimSpace(f.GetPath()), "/")
		content := f.GetContent()
		if p == "" || strings.TrimSpace(content) == "" {
			continue
		}
		switch p {
		case "buildroot.config", ".config", "buildroot/override":
			brParts = append(brParts, strings.TrimRight(content, "\n"))
		case "kernel/override":
			lxFragParts = append(lxFragParts, strings.TrimRight(content, "\n"))
		case "linux.config":
			lxFullParts = append(lxFullParts, strings.TrimRight(content, "\n"))
		}
	}
	return strings.Join(brParts, "\n"), strings.Join(lxFragParts, "\n"), strings.Join(lxFullParts, "\n")
}

// inferSkiffOSHostPrefix extracts a host SkiffOS checkout root from Buildroot
// config or hook script markers when present, ignoring sandbox-internal paths.
func inferSkiffOSHostPrefix(texts ...string) string {
	// Scan markers in order of specificity across all provided config/hook texts.
	markers := [][2]string{
		{"BR2_EXTERNAL_SKIFFOS_PATH=\"", "/configs-base/pre/buildroot_ext"},
		{"BR2_GLOBAL_PATCH_DIR=\"", "/configs-base/pre/buildroot_patches"},
		{"BR2_GLOBAL_PATCH_DIR=\"", "/configs/"},
		{"BR2_ROOTFS_OVERLAY=\"", "/configs/"},
		{"BR2_ROOTFS_POST_BUILD_SCRIPT=\"", "/workspaces/"},
		{"BR2_ROOTFS_PRE_BUILD_SCRIPT=\"", "/workspaces/"},
		{"export SKIFF_DIR=\"", ""},
		{"SKIFF_DIR=\"", ""},
		{"cd ", "/workspaces/"},
	}
	for _, text := range texts {
		for line := range strings.Lines(text) {
			trimmed := strings.TrimSpace(line)
			for _, m := range markers {
				rest, ok := strings.CutPrefix(trimmed, m[0])
				if !ok {
					continue
				}
				val := rest
				if strings.HasSuffix(m[0], "\"") {
					var foundQuote bool
					val, _, foundQuote = strings.Cut(rest, "\"")
					if !foundQuote {
						continue
					}
				}
				root := val
				if m[1] != "" {
					var foundMarker bool
					root, _, foundMarker = strings.Cut(val, m[1])
					if !foundMarker {
						continue
					}
				}
				root = strings.TrimRight(strings.TrimSpace(root), "/")
				if strings.HasPrefix(root, "/") && !isAllowedSandboxPath(root) {
					return root
				}
			}
		}
	}
	return ""
}

// rewriteComposedBuildrootConfig rewrites host/workspace paths in brText to
// sandbox-internal paths, isolates BR2_CCACHE_DIR, redirects staged
// .config_skiffos hooks, wires discovered patch/overlay dirs and
// /tmp/in/cfg/linux.fragment, and fails closed if any host path survives.
func rewriteComposedBuildrootConfig(
	brText string,
	hostPrefix string,
	tmpRoot string,
	patchDirs []string,
	overlayDirs []string,
	hasLinuxFragment bool,
	stagedHooks map[string]*fstest.MapFile,
) (string, error) {
	// Rewrite host checkout paths, ccache isolation, and staged hook script references.
	var out strings.Builder
	out.Grow(len(brText) + 512)
	for rawLine := range strings.Lines(brText) {
		line := strings.TrimRight(rawLine, "\r\n")
		if hostPrefix != "" {
			line = strings.ReplaceAll(line, hostPrefix, sandboxSkiffOSRoot)
		}
		if strings.HasPrefix(line, "BR2_CCACHE_DIR=") {
			line = `BR2_CCACHE_DIR="` + sandboxCcacheDir + `"`
		}
		line = collapseSandboxDoubleSlashes(line)
		if _, ok := stagedHooks["skiffos-hooks/pre_build.sh"]; ok {
			line = strings.ReplaceAll(line, sandboxSkiffOSRoot+"/workspaces/.config_skiffos/pre_build.sh", sandboxHooksPrefix+"/pre_build.sh")
		}
		if _, ok := stagedHooks["skiffos-hooks/post_build.sh"]; ok {
			line = strings.ReplaceAll(line, sandboxSkiffOSRoot+"/workspaces/.config_skiffos/post_build.sh", sandboxHooksPrefix+"/post_build.sh")
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	result := out.String()

	// Merge discovered sandbox patch dirs, overlay dirs, and kernel fragment path.
	if len(patchDirs) > 0 {
		result = mergeQuotedConfigPaths(result, "BR2_GLOBAL_PATCH_DIR", patchDirs)
	}
	if len(overlayDirs) > 0 {
		result = mergeQuotedConfigPaths(result, "BR2_ROOTFS_OVERLAY", overlayDirs)
	}
	if _, ok := stagedHooks["skiffos-hooks/apply_overlay_symlinks.sh"]; ok {
		result = prependQuotedConfigPaths(result, "BR2_ROOTFS_POST_BUILD_SCRIPT", []string{sandboxHooksPrefix + "/apply_overlay_symlinks.sh"})
	}
	if hasLinuxFragment {
		result = mergeQuotedConfigPaths(result, "BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES", []string{sandboxLinuxFragmentPath})
	}

	// Fail closed if any host path survived rewriting in buildroot.config.
	if err := rejectBuildrootHostPaths(result, hostPrefix, tmpRoot); err != nil {
		return "", err
	}
	return result, nil
}

// mergeQuotedConfigPaths appends deduplicated sandbox paths onto a quoted
// Buildroot Kconfig string symbol (such as BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES,
// BR2_GLOBAL_PATCH_DIR, or BR2_ROOTFS_OVERLAY), preserving existing order.
func mergeQuotedConfigPaths(cfgText, sym string, addPaths []string) string {
	// Skip rewriting when there are no paths to merge.
	if len(addPaths) == 0 {
		return cfgText
	}

	// Locate the last assignment or unset line for sym in cfgText.
	lines := strings.Split(strings.TrimRight(cfgText, "\n"), "\n")
	prefix := sym + "="
	unsetLine := "# " + sym + " is not set"
	matchIdx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) || trimmed == unsetLine {
			matchIdx = i
		}
	}

	// Merge existing quoted paths with addPaths without duplicates.
	var merged []string
	seen := make(map[string]struct{}, len(addPaths)+4)
	if matchIdx >= 0 && strings.HasPrefix(strings.TrimSpace(lines[matchIdx]), prefix) {
		rawVal := strings.TrimPrefix(strings.TrimSpace(lines[matchIdx]), prefix)
		rawVal = strings.Trim(rawVal, "\"")
		for tok := range strings.FieldsSeq(rawVal) {
			if _, dup := seen[tok]; dup {
				continue
			}
			seen[tok] = struct{}{}
			merged = append(merged, tok)
		}
	}
	for _, p := range addPaths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		merged = append(merged, trimmed)
	}
	rendered := sym + `="` + strings.Join(merged, " ") + `"`
	if matchIdx >= 0 {
		lines[matchIdx] = rendered
	} else {
		lines = append(lines, rendered)
	}
	return strings.Join(lines, "\n") + "\n"
}

// prependQuotedConfigPaths prepends deduplicated sandbox paths ahead of any
// existing paths in a quoted Buildroot Kconfig string symbol (such as
// BR2_ROOTFS_POST_BUILD_SCRIPT), preserving existing order for remaining items.
func prependQuotedConfigPaths(cfgText, sym string, prependPaths []string) string {
	// Skip rewriting when there are no paths to prepend.
	if len(prependPaths) == 0 {
		return cfgText
	}

	// Locate the last assignment or unset line for sym in cfgText.
	lines := strings.Split(strings.TrimRight(cfgText, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	prefix := sym + "="
	unsetLine := "# " + sym + " is not set"
	matchIdx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) || trimmed == unsetLine {
			matchIdx = i
		}
	}

	// Emit prependPaths first, followed by any non-duplicate existing paths.
	merged := make([]string, 0, len(prependPaths)+4)
	seen := make(map[string]struct{}, len(prependPaths)+4)
	for _, p := range prependPaths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		merged = append(merged, trimmed)
	}
	if matchIdx >= 0 && strings.HasPrefix(strings.TrimSpace(lines[matchIdx]), prefix) {
		rawVal := strings.TrimPrefix(strings.TrimSpace(lines[matchIdx]), prefix)
		rawVal = strings.Trim(rawVal, "\"")
		for tok := range strings.FieldsSeq(rawVal) {
			if _, dup := seen[tok]; dup {
				continue
			}
			seen[tok] = struct{}{}
			merged = append(merged, tok)
		}
	}
	rendered := sym + `="` + strings.Join(merged, " ") + `"`
	if matchIdx >= 0 {
		lines[matchIdx] = rendered
	} else {
		lines = append(lines, rendered)
	}
	return strings.Join(lines, "\n") + "\n"
}

// collectSelectedOverlayAbsoluteSymlinks gathers validated absolute guest
// symlinks exclusively from the selected root_overlay directories in exact
// SkiffOS layer precedence order. A regular file or relative symlink in a later
// selected layer overrides an earlier layer's absolute symlink at the same path.
func collectSelectedOverlayAbsoluteSymlinks(
	hostOverlayDirs []string,
	mounts []composedSourceMount,
) ([]os_build.OverlaySymlink, error) {
	// Walk each selected overlay directory in precedence order and track winning links.
	selected := make(map[string]string)
	for _, hostOverlayDir := range hostOverlayDirs {
		mount, relPrefix, ok := matchHostDirToMount(hostOverlayDir, mounts)
		if !ok {
			return nil, errors.Wrapf(os_build.ErrInvalidSpec, "unmapped root_overlay directory %q", hostOverlayDir)
		}

		// Clear earlier absolute symlinks overridden by regular files or relative links.
		if err := filepath.WalkDir(hostOverlayDir, func(p string, d fs.DirEntry, walkErr error) error {
			// Skip directories and remove any overridden overlay path from selected.
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(hostOverlayDir, p)
			if err != nil {
				return err
			}
			delete(selected, filepath.ToSlash(rel))
			return nil
		}); err != nil {
			return nil, errors.Wrapf(err, "walk selected root_overlay %q", hostOverlayDir)
		}

		// Apply captured absolute guest symlinks belonging to this selected overlay dir.
		dirPrefix := relPrefix + "/"
		if relPrefix == "" {
			dirPrefix = ""
		}
		for slashPath, target := range mount.capturedAbs {
			var overlayRel string
			if dirPrefix == "" {
				overlayRel = slashPath
			} else {
				var matched bool
				overlayRel, matched = strings.CutPrefix(slashPath, dirPrefix)
				if !matched || overlayRel == "" {
					continue
				}
			}
			selected[overlayRel] = target
		}
	}

	// Sort winning symlinks deterministically by guest-relative path.
	if len(selected) == 0 {
		return nil, nil
	}
	out := make([]os_build.OverlaySymlink, 0, len(selected))
	for rel, target := range selected {
		out = append(out, os_build.OverlaySymlink{RelPath: rel, Target: target})
	}
	slices.SortFunc(out, func(a, b os_build.OverlaySymlink) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	return out, nil
}

// matchHostDirToMount locates the composedSourceMount containing hostDir and
// returns its slash-separated relative path beneath mount.hostDir.
func matchHostDirToMount(hostDir string, mounts []composedSourceMount) (composedSourceMount, string, bool) {
	// Match hostDir against each checked-out source root in mount order.
	for _, m := range mounts {
		rel, err := filepath.Rel(m.hostDir, hostDir)
		if err != nil {
			continue
		}
		slashRel := filepath.ToSlash(rel)
		if slashRel == ".." || strings.HasPrefix(slashRel, "../") {
			continue
		}
		if slashRel == "." {
			return m, "", true
		}
		return m, slashRel, true
	}
	return composedSourceMount{}, "", false
}

// overlaySymlinksHookPrologue is the POSIX /bin/sh prologue for
// apply_overlay_symlinks.sh. It resolves TARGET_DIR physically and walks every
// ancestor component before creating directories or symlinks so an escaping
// symlink ancestor can never redirect mkdir or ln outside TARGET_DIR while
// safe in-target directory aliases (for example lib -> usr/lib) remain allowed.
const overlaySymlinksHookPrologue = `#!/bin/sh
set -eu
# Restore validated SkiffOS root_overlay absolute guest symlinks into TARGET_DIR.
SW_TARGET_DIR="${1:-${TARGET_DIR:-}}"
if [ -z "${SW_TARGET_DIR}" ]; then
  echo "apply_overlay_symlinks.sh: TARGET_DIR is empty" >&2
  exit 1
fi
SW_TARGET_ROOT="$(cd -P -- "${SW_TARGET_DIR}" && pwd -P)"

sw_safe_install_symlink() {
  sw_target="$1"
  sw_rel="$2"
  sw_cur="${SW_TARGET_ROOT}"
  case "${sw_rel}" in
    */*)
      sw_parent="${sw_rel%/*}"
      sw_leaf="${sw_rel##*/}"
      sw_rest="${sw_parent}"
      while [ -n "${sw_rest}" ]; do
        case "${sw_rest}" in
          */*)
            sw_seg="${sw_rest%%/*}"
            sw_rest="${sw_rest#*/}"
            ;;
          *)
            sw_seg="${sw_rest}"
            sw_rest=""
            ;;
        esac
        if [ -z "${sw_seg}" ] || [ "${sw_seg}" = "." ] || [ "${sw_seg}" = ".." ]; then
          echo "apply_overlay_symlinks.sh: invalid path segment in ${sw_rel}" >&2
          exit 1
        fi
        sw_next="${sw_cur}/${sw_seg}"
        if [ -L "${sw_next}" ]; then
          sw_resolved="$(cd -P -- "${sw_next}" 2>/dev/null && pwd -P)" || {
            echo "apply_overlay_symlinks.sh: refusing unresolved symlink ancestor ${sw_next}" >&2
            exit 1
          }
          case "${sw_resolved}" in
            "${SW_TARGET_ROOT}"|"${SW_TARGET_ROOT}"/*)
              sw_cur="${sw_resolved}"
              ;;
            *)
              echo "apply_overlay_symlinks.sh: refusing escaping symlink ancestor ${sw_next} -> ${sw_resolved}" >&2
              exit 1
              ;;
          esac
        elif [ -d "${sw_next}" ]; then
          sw_cur="${sw_next}"
        elif [ -e "${sw_next}" ]; then
          echo "apply_overlay_symlinks.sh: non-directory ancestor ${sw_next}" >&2
          exit 1
        else
          mkdir -- "${sw_next}"
          sw_cur="${sw_next}"
        fi
      done
      ;;
    *)
      sw_leaf="${sw_rel}"
      ;;
  esac
  ln -sfn -- "${sw_target}" "${sw_cur}/${sw_leaf}"
}
`

// renderOverlaySymlinksHookScript generates a POSIX /bin/sh Buildroot
// post-build hook script that recreates every validated absolute guest symlink
// inside TARGET_DIR without referencing any host paths or writing through
// escaping symlink ancestors.
func renderOverlaySymlinksHookScript(symlinks []os_build.OverlaySymlink) string {
	// Emit the ancestor-checked POSIX shell prologue and each single-quoted install call.
	var out strings.Builder
	out.Grow(len(overlaySymlinksHookPrologue) + len(symlinks)*96)
	out.WriteString(overlaySymlinksHookPrologue)
	for _, s := range symlinks {
		out.WriteString("sw_safe_install_symlink '" + escapeShellSingleQuote(s.Target) + "' '" + escapeShellSingleQuote(s.RelPath) + "'\n")
	}
	return out.String()
}

// escapeShellSingleQuote escapes single quotes for inclusion inside a POSIX
// single-quoted string literal.
func escapeShellSingleQuote(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}

// stageRewrittenSkiffOSHooks reads optional bind_env.sh, pre_build.sh, and
// post_build.sh from cfgSkiffDir, rewrites host/workspace paths into sandbox
// paths, strips terminal-only tput sequences, rejects surviving host paths,
// and returns staged MapFiles under skiffos-hooks/.
func stageRewrittenSkiffOSHooks(
	cfgSkiffDir string,
	hostPrefix string,
	tmpRoot string,
) (map[string]*fstest.MapFile, string, error) {
	// Read any existing .config_skiffos hook scripts from the checked-out SkiffOS tree.
	type hookSpec struct {
		name   string
		mode   fs.FileMode
		isBind bool
	}
	specs := []hookSpec{
		{name: "bind_env.sh", mode: 0o644, isBind: true},
		{name: "pre_build.sh", mode: 0o755},
		{name: "post_build.sh", mode: 0o755},
	}
	rawByName := make(map[string]string, len(specs))
	var texts []string
	for _, sp := range specs {
		raw, err := os.ReadFile(filepath.Join(cfgSkiffDir, sp.name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, "", errors.Wrapf(err, "read skiffos hook %s", sp.name)
		}
		rawByName[sp.name] = string(raw)
		texts = append(texts, string(raw))
	}
	if len(rawByName) == 0 {
		return nil, "", nil
	}
	if hostPrefix == "" {
		hostPrefix = inferSkiffOSHostPrefix(texts...)
	}

	// Rewrite each present hook script for sandbox execution and reject surviving host paths.
	staged := make(map[string]*fstest.MapFile, len(rawByName))
	for _, sp := range specs {
		raw, ok := rawByName[sp.name]
		if !ok {
			continue
		}
		var rewritten string
		if sp.isBind {
			rewritten = rewriteSkiffOSBindEnv(raw, hostPrefix)
		} else {
			rewritten = rewriteSkiffOSHookScript(raw, hostPrefix)
		}
		if err := rejectHostPathReferences(sp.name, rewritten, hostPrefix, tmpRoot); err != nil {
			return nil, "", err
		}
		staged["skiffos-hooks/"+sp.name] = &fstest.MapFile{
			Data: []byte(rewritten),
			Mode: sp.mode,
		}
	}
	return staged, hostPrefix, nil
}

// rewriteSkiffOSBindEnv rewrites SkiffOS environment paths in bind_env.sh for
// inside the offline Bubblewrap sandbox.
func rewriteSkiffOSBindEnv(raw, hostPrefix string) string {
	// Rewrite host checkout roots and bind buildroot/workspace dirs to O=.
	var out strings.Builder
	out.Grow(len(raw) + 256)
	for rawLine := range strings.Lines(raw) {
		line := strings.TrimRight(rawLine, "\r\n")
		if hostPrefix != "" {
			line = strings.ReplaceAll(line, hostPrefix, sandboxSkiffOSRoot)
		}
		switch {
		case strings.HasPrefix(line, "export SKIFF_BUILDROOT_DIR="):
			line = `export SKIFF_BUILDROOT_DIR="${BASE_DIR:-` + sandboxBuildOutDir + `}"`
		case strings.HasPrefix(line, "export SKIFF_WORKSPACE_DIR="):
			line = `export SKIFF_WORKSPACE_DIR="${BASE_DIR:-` + sandboxBuildOutDir + `}"`
		}
		line = collapseSandboxDoubleSlashes(line)
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}

// rewriteSkiffOSHookScript rewrites host paths, redirects cd into the sandbox
// output directory, strips terminal-only tput sequences, and redirects
// bind_env.sh sourcing to /tmp/in/cfg/skiffos-hooks/bind_env.sh.
func rewriteSkiffOSHookScript(raw, hostPrefix string) string {
	// Rewrite each hook line into sandbox-internal paths.
	var out strings.Builder
	out.Grow(len(raw) + 256)
	for rawLine := range strings.Lines(raw) {
		line := strings.TrimRight(rawLine, "\r\n")
		if hostPrefix != "" {
			line = strings.ReplaceAll(line, hostPrefix, sandboxSkiffOSRoot)
		}
		line = strings.ReplaceAll(line, "$(tput smso)", "")
		line = strings.ReplaceAll(line, "$(tput sgr0)", "")
		line = collapseSandboxDoubleSlashes(line)
		line = strings.ReplaceAll(line, sandboxSkiffOSRoot+"/workspaces/.config_skiffos/bind_env.sh", sandboxHooksPrefix+"/bind_env.sh")
		if strings.HasPrefix(strings.TrimSpace(line), "cd "+sandboxSkiffOSRoot+"/workspaces/") {
			line = `cd "${BASE_DIR:-` + sandboxBuildOutDir + `}"`
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}

// collapseSandboxDoubleSlashes normalizes "//" inside rewritten /tmp/in/ path
// strings without altering URL schemes such as "https://".
func collapseSandboxDoubleSlashes(line string) string {
	// Collapse repeated slashes only in the suffix starting at /tmp/in/.
	for strings.Contains(line, "/tmp/in/") {
		idx := strings.Index(line, "/tmp/in/")
		if idx < 0 {
			break
		}
		next := strings.ReplaceAll(line[idx:], "//", "/")
		updated := line[:idx] + next
		if updated == line {
			break
		}
		line = updated
	}
	return line
}

// rejectBuildrootHostPaths fails closed if brText still contains host home
// paths, unrewritten hostPrefix/tmpRoot references, or non-sandbox absolute
// paths inside path-valued Buildroot Kconfig symbols.
func rejectBuildrootHostPaths(brText, hostPrefix, tmpRoot string) error {
	// Check generic host path references across all lines first.
	if err := rejectHostPathReferences("buildroot.config", brText, hostPrefix, tmpRoot); err != nil {
		return err
	}

	// Verify every path-valued Buildroot symbol uses only sandbox-internal absolute paths.
	pathSymbols := map[string]struct{}{
		"BR2_EXTERNAL_SKIFFOS_PATH":              {},
		"BR2_GLOBAL_PATCH_DIR":                   {},
		"BR2_ROOTFS_OVERLAY":                     {},
		"BR2_ROOTFS_PRE_BUILD_SCRIPT":            {},
		"BR2_ROOTFS_POST_BUILD_SCRIPT":           {},
		"BR2_ROOTFS_POST_IMAGE_SCRIPT":           {},
		"BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES": {},
		"BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE":    {},
		"BR2_CCACHE_DIR":                         {},
	}
	for rawLine := range strings.Lines(brText) {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		sym, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		if _, check := pathSymbols[sym]; !check {
			continue
		}
		unquoted := strings.Trim(val, "\"")
		for tok := range strings.FieldsSeq(unquoted) {
			if strings.HasPrefix(tok, "/") && !isAllowedSandboxPath(tok) {
				return errors.Wrapf(os_build.ErrInvalidSpec, "buildroot.config %s contains host path %q", sym, tok)
			}
		}
	}
	return nil
}

// rejectHostPathReferences fails closed if text still contains /home/, /Users/,
// unrewritten hostPrefix, or ephemeral tmpRoot paths.
func rejectHostPathReferences(label, text, hostPrefix, tmpRoot string) error {
	// Scan every line for forbidden host filesystem path prefixes.
	for rawLine := range strings.Lines(text) {
		line := strings.TrimSpace(rawLine)
		if strings.Contains(line, "/home/") || strings.Contains(line, "/Users/") {
			return errors.Wrapf(os_build.ErrInvalidSpec, "%s still contains host home reference: %s", label, line)
		}
		if hostPrefix != "" && strings.Contains(line, hostPrefix) {
			return errors.Wrapf(os_build.ErrInvalidSpec, "%s still contains host prefix %q: %s", label, hostPrefix, line)
		}
		if tmpRoot != "" && strings.Contains(line, tmpRoot) {
			return errors.Wrapf(os_build.ErrInvalidSpec, "%s still contains ephemeral checkout path %q: %s", label, tmpRoot, line)
		}
	}
	return nil
}

// isAllowedSandboxPath reports whether p stays strictly within sandbox-internal
// input, work, output, or verified ToolRoot /opt/ mount prefixes.
func isAllowedSandboxPath(p string) bool {
	return p == "/tmp/in" || strings.HasPrefix(p, "/tmp/in/") ||
		p == "/tmp/work" || strings.HasPrefix(p, "/tmp/work/") ||
		p == "/tmp/out" || strings.HasPrefix(p, "/tmp/out/") ||
		p == "/opt" || strings.HasPrefix(p, "/opt/")
}

// appendOverrideFragmentsToCfg preserves normalized override fragments under
// cfg/overrides/<path> and copies any buildroot_ext/ tree into cfg/external/.
// Returns true when a standalone external.desc tree was populated.
func appendOverrideFragmentsToCfg(mfs fstest.MapFS, frags []*os_workspace.WorkspaceOverrideFragment) bool {
	// Copy clean override fragments into cfg/overrides/ and detect standalone external trees.
	hasExternal := false
	for _, f := range frags {
		p := strings.TrimPrefix(strings.TrimSpace(f.GetPath()), "/")
		if p == "" || strings.Contains(p, "..") || strings.ContainsRune(p, '\\') {
			continue
		}
		if rest, ok := strings.CutPrefix(p, "buildroot_ext/"); ok && rest != "" {
			extPath := "external/" + rest
			addMapFSParentDirs(mfs, extPath)
			mfs[extPath] = &fstest.MapFile{Data: []byte(f.GetContent()), Mode: 0o644}
			if rest == "external.desc" {
				hasExternal = true
			}
			continue
		}
		ovPath := "overrides/" + p
		addMapFSParentDirs(mfs, ovPath)
		mfs[ovPath] = &fstest.MapFile{Data: []byte(f.GetContent()), Mode: 0o644}
	}
	return hasExternal
}

// checkoutResolvedSourceToTemp exports one verified Space World source object
// (UnixFS, Git Repo commit, or Git Worktree) into dstDir without reading host
// paths or creating absolute symlinks on disk, returning any validated
// root_overlay/ absolute guest symlinks captured during checkout.
func checkoutResolvedSourceToTemp(
	ctx context.Context,
	parentWS world.WorldState,
	src ResolvedInput,
	dstDir string,
) (map[string]string, error) {
	// Dispatch checkout strictly from parentWS by verified source kind.
	switch src.Kind {
	case sourceKindUnixFS:
		var captured map[string]string
		err := parentWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
			// Mount the pinned UnixFS directory root as a read-only FSHandle.
			srcCs := cs.Clone()
			srcCs.SetRootRef(src.RootRef)
			srcFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, srcCs, nil)
			defer srcFS.Release()
			handle, err := unixfs.NewFSHandle(srcFS)
			if err != nil {
				return err
			}
			defer handle.Release()

			// Export to dstDir without creating absolute symlinks on disk.
			var capErr error
			captured, capErr = os_build.CheckoutSkiffOSHandleCapturingOverlaySymlinks(ctx, handle, dstDir)
			return capErr
		})
		return captured, err
	case sourceKindGitRepo:
		var captured map[string]string
		_, _, err := git_world.AccessWorldObjectRepo(ctx, parentWS, src.SourceKey, false, nil, nil, nil, func(repo *git.Repository) error {
			// Resolve the pinned commit and its root tree from the World git repo.
			commit, cerr := repo.CommitObject(plumbing.NewHash(src.Pin))
			if cerr != nil {
				return cerr
			}
			tree, terr := commit.Tree()
			if terr != nil {
				return terr
			}

			// Check out the pinned git tree into dstDir via a read-only UnixFS handle.
			gitFS := unixfs_git.NewGitFSCursor(repo.Storer, tree, "")
			handle, herr := unixfs.NewFSHandle(gitFS)
			if herr != nil {
				gitFS.Release()
				return herr
			}
			defer handle.Release()
			var capErr error
			captured, capErr = os_build.CheckoutSkiffOSHandleCapturingOverlaySymlinks(ctx, handle, dstDir)
			return capErr
		})
		return captured, err
	case sourceKindGitWorktree:
		if src.RootRef == nil || src.RootRef.GetEmpty() {
			return nil, errors.Wrap(ErrSourcePinMismatch, "worktree immutable root ref is empty")
		}
		var captured map[string]string
		err := parentWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
			// Mount the exact content-addressed workdir root ref as a read-only FSHandle.
			srcCs := cs.Clone()
			srcCs.SetRootRef(src.RootRef)
			srcFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, srcCs, nil)
			defer srcFS.Release()
			handle, err := unixfs.NewFSHandle(srcFS)
			if err != nil {
				return err
			}
			defer handle.Release()

			// Export to dstDir without creating absolute symlinks on disk.
			var capErr error
			captured, capErr = os_build.CheckoutSkiffOSHandleCapturingOverlaySymlinks(ctx, handle, dstDir)
			return capErr
		})
		return captured, err
	default:
		return nil, errors.Wrapf(os_build.ErrInvalidSpec, "cannot compose cfg from source kind %q", src.Kind)
	}
}

// digestCfgMapFS computes a deterministic SHA-256 hex digest over all files in
// mfs and externalPaths.
func digestCfgMapFS(mfs fstest.MapFS, externalPaths []string) string {
	// Sort paths so map iteration order never perturbs the cfg digest.
	paths := make([]string, 0, len(mfs))
	for p, f := range mfs {
		if f.Mode&fs.ModeDir != 0 {
			continue
		}
		paths = append(paths, p)
	}
	slices.SortFunc(paths, cmp.Compare)

	// Hash each file path + payload and every ordered BR2_EXTERNAL path.
	h := sha256.New()
	for _, p := range paths {
		_, _ = h.Write([]byte("file=" + p + "\x00"))
		_, _ = h.Write(mfs[p].Data)
		_, _ = h.Write([]byte("\x00"))
	}
	for _, ext := range externalPaths {
		_, _ = h.Write([]byte("ext=" + ext + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// firstBlockingDiagnostic formats the first error diagnostic message from diags.
func firstBlockingDiagnostic(diags []*os_kconfig.Diagnostic) string {
	for _, d := range diags {
		if d.GetSeverity() == os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR {
			return d.GetMessage()
		}
	}
	return "blocking layer error"
}

// ensureTrailingNewline returns s as bytes ending with a single newline.
func ensureTrailingNewline(s string) []byte {
	trimmed := strings.TrimRight(s, "\n")
	return []byte(trimmed + "\n")
}
