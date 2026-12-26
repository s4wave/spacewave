//go:build !js

package web_pkg

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// tsExtensions are the file extensions to try when resolving an entry point.
var tsExtensions = []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}

// indexFiles are the index file names to try when resolving a directory entry point.
var indexFiles = []string{
	"index.ts", "index.tsx", "index.js", "index.jsx", "index.mjs",
}

// WebPkgEntrypointConfig is the subset of entrypoint config needed for resolution.
// Avoids importing web/bundler proto types to prevent import cycles.
type WebPkgEntrypointConfig struct {
	// Path is the subpath export specifier (e.g. ".", "./object").
	Path string
}

// resolveWebPkgEntrypoints resolves the entry points for a web package
// into file paths relative to pkgRoot.
//
// For project-local packages (no package.json with exports):
//   - Uses configured entrypoints, or defaults to ["."].
//   - "." resolves to the root index file.
//   - "./foo" resolves to foo.ts, foo.tsx, foo/index.ts, etc.
//
// For node_modules packages (has package.json):
//   - Always serves the root import: the exports "." target, then module or main.
//   - Configured entrypoints add subpaths, resolved through the exports map
//     ("./langs" -> "dist/langs.mjs") or else as local files.
func resolveWebPkgEntrypoints(
	pkgRoot string,
	entrypoints []WebPkgEntrypointConfig,
) ([]string, error) {
	// Check if this is a node_modules package by looking for package.json.
	pkgJsonPath := filepath.Join(pkgRoot, "package.json")
	pkgJsonData, pkgJsonErr := os.ReadFile(pkgJsonPath)
	isNodeModule := pkgJsonErr == nil && len(pkgJsonData) > 0

	// Resolve the package entrypoints through its manifest when present.
	if isNodeModule {
		return resolveNodeModuleEntrypoints(pkgRoot, pkgJsonData, entrypoints)
	}
	return resolveLocalEntrypoints(pkgRoot, entrypoints)
}

// resolveLocalEntrypoints resolves entry points for a project-local package.
func resolveLocalEntrypoints(
	pkgRoot string,
	entrypoints []WebPkgEntrypointConfig,
) ([]string, error) {
	// Default to the root index if no entrypoints are configured.
	if len(entrypoints) == 0 {
		entrypoints = []WebPkgEntrypointConfig{{Path: "."}}
	}

	// Collect the files served by each local package entrypoint.
	var imports []string
	for _, ep := range entrypoints {
		// Treat an empty local subpath as the package root.
		subpath := ep.Path
		if subpath == "" {
			subpath = "."
		}

		// Resolve the local subpath and retain its bundleable files.
		resolved, err := resolveSubpathEntrypoints(pkgRoot, subpath)
		if err != nil {
			return nil, errors.Wrapf(err, "resolve entrypoint %q", subpath)
		}
		imports = append(imports, resolved...)
	}
	return imports, nil
}

// resolveNodeModuleEntrypoints resolves entry points for a node_modules package.
//
// The package root import is always served so bare imports resolve. Explicit
// entrypoints add subpaths, each resolved through the package.json exports map
// when the package exports it, so the served file matches what a consumer's
// subpath import resolves to.
func resolveNodeModuleEntrypoints(
	pkgRoot string,
	pkgJsonData []byte,
	entrypoints []WebPkgEntrypointConfig,
) ([]string, error) {
	// Parse the package manifest for root and subpath exports.
	var p fastjson.Parser
	v, err := p.ParseBytes(pkgJsonData)
	if err != nil {
		return nil, errors.Wrap(err, "parse package.json")
	}

	// Resolve the package root import before adding explicit entrypoints.
	rootImport := resolvePackageJSONRootImport(v)
	if len(entrypoints) == 0 {
		if rootImport != "" {
			return []string{rootImport}, nil
		}
		// No JS exports/main/module: treat as local package for entrypoint resolution.
		return resolveLocalEntrypoints(pkgRoot, nil)
	}

	// Collect distinct imports while preserving package export order.
	var imports []string
	seenImports := make(map[string]struct{})
	add := func(imps ...string) {
		for _, imp := range imps {
			if imp == "" {
				continue
			}
			if _, seen := seenImports[imp]; !seen {
				seenImports[imp] = struct{}{}
				imports = append(imports, imp)
			}
		}
	}
	add(rootImport)
	exports := v.Get("exports")
	for _, ep := range entrypoints {
		// Prefer the manifest export for the configured package subpath, skipping
		// type-only or non-bundleable exports declared by package.json.
		if exported, declared := resolvePackageJSONSubpathExport(exports, ep.Path); declared {
			add(exported)
			continue
		}

		// Resolve unexported package subpaths from local files.
		resolved, err := resolveLocalEntrypoints(pkgRoot, []WebPkgEntrypointConfig{ep})
		if err != nil {
			return nil, err
		}
		add(resolved...)
	}
	return imports, nil
}

func resolvePackageJSONRootImport(v *fastjson.Value) string {
	if v == nil {
		return ""
	}

	if exports := v.Get("exports"); exports != nil {
		if root := resolvePackageJSONRootExport(exports); root != "" {
			return root
		}
	}

	for _, entryBytes := range [][]byte{v.GetStringBytes("module"), v.GetStringBytes("main")} {
		entry := string(entryBytes)
		if entry == "" {
			continue
		}
		if importPath, ok := normalizeResolvedExport(entry); ok {
			return importPath
		}
	}
	return ""
}

func resolvePackageJSONRootExport(exports *fastjson.Value) string {
	// Leave packages without an exports value unresolved.
	if exports == nil {
		return ""
	}

	// Normalize a direct root export to a bundleable import path.
	if s := string(exports.GetStringBytes()); s != "" {
		importPath, ok := normalizeResolvedExport(s)
		if !ok {
			return ""
		}
		return importPath
	}

	// Find the root export while distinguishing subpath maps from conditions.
	root := exports.Get(".")
	if root == nil {
		obj := exports.GetObject()
		if obj != nil {
			hasSubpath := false
			obj.Visit(func(k []byte, _ *fastjson.Value) {
				key := string(k)
				if strings.HasPrefix(key, ".") || strings.HasPrefix(key, "#") {
					hasSubpath = true
				}
			})
			if hasSubpath {
				return ""
			}
		}
		root = exports
	}

	// Resolve the root export conditions to a bundleable import path.
	resolved := resolveExportCondition(root)
	if resolved == "" {
		return ""
	}
	importPath, ok := normalizeResolvedExport(resolved)
	if !ok {
		return ""
	}
	return importPath
}

// resolvePackageJSONSubpathExport resolves an entrypoint subpath such as
// "./langs" through a package.json exports map to its bundleable target.
// declared is true when package.json explicitly declares the subpath, even if
// the export is type-only (for example "./types": {"types": "./dist/types.d.mts"}).
func resolvePackageJSONSubpathExport(exports *fastjson.Value, subpath string) (string, bool) {
	// Normalize the requested package subpath before looking up its export.
	if exports == nil {
		return "", false
	}
	if subpath == "" || subpath == "." {
		root := resolvePackageJSONRootExport(exports)
		return root, root != ""
	}
	if !strings.HasPrefix(subpath, "./") {
		subpath = "./" + subpath
	}

	// Resolve the subpath export conditions to a bundleable import path.
	entry := exports.Get(subpath)
	if entry == nil {
		return "", false
	}
	resolved := resolveExportCondition(entry)
	if resolved == "" {
		return "", true
	}
	importPath, ok := normalizeResolvedExport(resolved)
	if !ok {
		return "", true
	}
	return importPath, true
}

// resolveExportCondition resolves a package.json export value to a file path.
// Handles string values and nested condition objects (import > default > require).
func resolveExportCondition(raw *fastjson.Value) string {
	// Leave missing export conditions unresolved.
	if raw == nil {
		return ""
	}

	// Try a string value first.
	if s := string(raw.GetStringBytes()); s != "" {
		return s
	}

	// Try a condition object.
	obj := raw.GetObject()
	if obj == nil {
		return ""
	}

	// Prefer import > default > require.
	for _, key := range []string{"import", "default", "require"} {
		if result := resolveExportCondition(raw.Get(key)); result != "" {
			return result
		}
	}

	// If no standard condition matched, try the first value.
	first := ""
	obj.Visit(func(_ []byte, val *fastjson.Value) {
		if first == "" {
			first = resolveExportCondition(val)
		}
	})
	return first
}

func normalizeResolvedExport(resolved string) (string, bool) {
	// Skip wildcard resolved paths.
	if strings.Contains(resolved, "*") {
		return "", false
	}

	// Skip non-bundleable exports (types, binary, license).
	ext := filepath.Ext(resolved)
	switch ext {
	case ".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx", ".css":
	default:
		return "", false
	}

	return strings.TrimPrefix(resolved, "./"), true
}

// resolveSubpathEntrypoints resolves a subpath specifier (like ".", "./object")
// to one or more file paths relative to pkgRoot. The paths become import
// specifiers and URLs, so they use forward slashes on every platform.
//
// Resolution order:
//  1. Direct file match (with extensions): "./foo" -> "foo.ts"
//  2. Explicit file path: "./style/app.css" -> "style/app.css"
//  3. Directory index plus direct script files:
//     "./foo" -> "foo/index.ts", "foo/Feature.tsx", ...
//
// Nested directories are separate entrypoints, and test files are not bundled.
func resolveSubpathEntrypoints(pkgRoot, subpath string) ([]string, error) {
	// Normalize: strip leading "./"
	rel := strings.TrimPrefix(subpath, "./")
	if rel == "." || rel == "" {
		rel = ""
	}

	// Try as a direct file first (with extensions).
	if rel != "" {
		for _, ext := range tsExtensions {
			candidate := rel + ext
			if fileExists(filepath.Join(pkgRoot, candidate)) {
				return []string{candidate}, nil
			}
		}
	}

	// If rel already has an extension and the file exists, use it directly.
	if rel != "" && filepath.Ext(rel) != "" {
		if fileExists(filepath.Join(pkgRoot, rel)) {
			return []string{rel}, nil
		}
	}

	// Collect directory entrypoint files once in discovery order.
	dir := rel
	var files []string
	seen := make(map[string]struct{})
	addFile := func(candidate string) {
		if _, ok := seen[candidate]; ok {
			return
		}
		seen[candidate] = struct{}{}
		files = append(files, candidate)
	}

	// Include the directory index first so package-barrel imports keep their
	// stable root while direct subpath imports from the same directory are served.
	for _, idx := range indexFiles {
		candidate := path.Join(dir, idx)
		if fileExists(filepath.Join(pkgRoot, candidate)) {
			addFile(candidate)
			break
		}
	}

	// Scan the directory for direct bundleable files. Nested directories are
	// separate entrypoints so callers choose which subtrees become public.
	absDir := filepath.Join(pkgRoot, dir)
	if info, err := os.Stat(absDir); err == nil && info.IsDir() {
		entries, err := os.ReadDir(absDir)
		if err != nil {
			return nil, errors.Wrapf(err, "read directory %q", subpath)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if !isBundleableEntrypointFile(entry.Name()) {
				continue
			}
			addFile(path.Join(dir, entry.Name()))
		}
	}

	// Return the discovered entrypoint files or report an unresolved subpath.
	if len(files) != 0 {
		return files, nil
	}
	return nil, errors.Errorf("could not resolve entry point %q in %s", subpath, pkgRoot)
}

// isBundleableEntrypointFile reports whether a directory entrypoint serves a
// direct file. Stylesheets are excluded: consumers keep CSS imports in their
// own bundle (webAssetExts in bldr/web/bundler/vite/plugin.ts) so their
// Tailwind and PostCSS pipeline processes them, and the web pkg build has no
// such pipeline, so it cannot build a Tailwind source such as
// web/style/app.css. An explicit "./dir/file.css" entrypoint still resolves.
func isBundleableEntrypointFile(name string) bool {
	if strings.Contains(name, ".test.") {
		return false
	}
	switch filepath.Ext(name) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		return true
	default:
		return false
	}
}

// ResolveWebPkgRefsFromConfig builds WebPkgRef entries from config and
// Vite-discovered roots. Entry points are resolved from config (entrypoints
// field or package.json exports) rather than regex-discovered subpaths.
//
// viteRefs provides package roots discovered by the Vite plugin during the
// main build. These are used to determine the filesystem root for each
// package. Packages not found in viteRefs are resolved via node_modules.
//
// configEntrypoints maps web pkg ID to its entrypoint configs (from
// WebPkgRefConfig.Entrypoints). Pass nil for packages that should use defaults.
func ResolveWebPkgRefsFromConfig(
	codeRootPath string,
	pkgConfigs []WebPkgResolveConfig,
	viteRefs []*WebPkgRef,
	excludedIDs map[string]struct{},
) ([]*WebPkgRef, error) {
	// Build a lookup of roots from the Vite build.
	rootsByID := make(map[string]string, len(viteRefs))
	for _, ref := range viteRefs {
		rootsByID[ref.GetWebPkgId()] = ref.GetWebPkgRoot()
	}

	// Collect references for the configured packages that can be served.
	var refs []*WebPkgRef
	for _, conf := range pkgConfigs {
		// Skip package configurations without an included package identifier.
		pkgID := conf.ID
		if pkgID == "" || conf.Exclude {
			continue
		}
		if _, excluded := excludedIDs[pkgID]; excluded {
			continue
		}

		// Determine package root.
		pkgRoot := rootsByID[pkgID]
		if pkgRoot == "" {
			pkgRoot = resolveTSConfigWebPkgRoot(codeRootPath, pkgID)
		}
		if pkgRoot == "" {
			pkgRoot = resolveMaterializedWebPkgRoot(codeRootPath, pkgID)
		}
		if pkgRoot == "" {
			candidate := filepath.Join(codeRootPath, "node_modules", pkgID)
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				pkgRoot = candidate
			}
		}
		if pkgRoot == "" {
			continue
		}

		// Resolve entry points from config.
		imports, err := resolveWebPkgEntrypoints(pkgRoot, conf.Entrypoints)
		if err != nil {
			return nil, errors.Wrapf(err, "resolve entry points for web pkg %s", pkgID)
		}
		if len(imports) == 0 {
			continue
		}

		// Retain the resolved package root and imports in its reference.
		refs = append(refs, &WebPkgRef{
			WebPkgId:   pkgID,
			WebPkgRoot: pkgRoot,
			Imports:    imports,
		})
	}

	// Order package references by identifier for the caller.
	SortWebPkgRefs(refs)
	return refs, nil
}

// resolveMaterializedWebPkgRoot resolves a scoped web pkg "@scope/name" to a
// materialized "<codeRoot>/.scope/name" directory. A downstream app that
// consumes a web pkg from a Go module populates this directory from the module
// source, because go mod vendor strips the module's pure-TS dirs from the
// vendor tree. The monorepo build resolves the pkg from its own source via the
// earlier stages and never creates this directory, so this stage is inert
// there. Only single-segment scoped IDs map, so "@scope/name" maps to
// ".scope/name".
func resolveMaterializedWebPkgRoot(codeRootPath, pkgID string) string {
	// Require a scoped package identifier before resolving its materialized root.
	if !strings.HasPrefix(pkgID, "@") {
		return ""
	}
	slash := strings.IndexByte(pkgID, '/')
	if slash < 0 {
		return ""
	}

	// Require a single package name within the materialized scope.
	scope := pkgID[1:slash]
	name := pkgID[slash+1:]
	if scope == "" || name == "" || strings.ContainsRune(name, '/') {
		return ""
	}

	// Resolve the materialized package directory under the code root.
	candidate := filepath.Join(codeRootPath, "."+scope, name)
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		return candidate
	}
	return ""
}

func resolveTSConfigWebPkgRoot(codeRootPath, pkgID string) string {
	// Read the TypeScript configuration used to locate local package roots.
	tsConfigPath := filepath.Join(codeRootPath, "tsconfig.json")
	tsConfigData, err := os.ReadFile(tsConfigPath)
	if err != nil {
		return ""
	}

	// Parse the TypeScript configuration for compiler path mappings.
	var p fastjson.Parser
	v, err := p.ParseBytes(tsConfigData)
	if err != nil {
		return ""
	}

	// Require compiler path mappings before resolving a package root.
	paths := v.Get("compilerOptions", "paths")
	if paths == nil {
		return ""
	}

	// Prefer the exact package mapping before trying its wildcard mapping.
	if root := resolveTSConfigPathTarget(codeRootPath, paths.Get(pkgID)); root != "" {
		return root
	}
	return resolveTSConfigPathTarget(codeRootPath, paths.Get(pkgID+"/*"))
}

func resolveTSConfigPathTarget(codeRootPath string, raw *fastjson.Value) string {
	// Require a nonempty target array for the TypeScript path mapping.
	if raw == nil {
		return ""
	}
	values := raw.GetArray()
	if len(values) == 0 {
		return ""
	}

	// Remove wildcard suffixes from the first TypeScript path target.
	target := strings.TrimSpace(string(values[0].GetStringBytes()))
	if target == "" {
		return ""
	}
	target = strings.TrimSuffix(target, "/*")
	target = strings.TrimSuffix(target, "*")
	target = strings.TrimSuffix(target, "/")
	if target == "" {
		return ""
	}

	// Resolve the TypeScript path target against the code root.
	if !filepath.IsAbs(target) {
		target = filepath.Join(codeRootPath, target)
	}
	target = filepath.Clean(target)

	// Require the resolved TypeScript path target to be a directory.
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return ""
	}
	return target
}

// fileExists reports whether the named file exists and is not a directory.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
