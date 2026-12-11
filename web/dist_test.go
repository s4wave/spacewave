package app_web

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"

	spacewave "github.com/s4wave/spacewave"
	"github.com/s4wave/spacewave/bldr"
)

// TestDistSourcesCoverManifestEntrypoints checks that every @s4wave/web
// entrypoint declared in bldr.star has an embedded source.
func TestDistSourcesCoverManifestEntrypoints(t *testing.T) {
	entrypoints := manifestWebEntrypoints(t)
	for _, entrypoint := range entrypoints {
		exists, err := embeddedEntrypointSource(entrypoint)
		if err != nil {
			t.Fatalf("inspect embedded entrypoint %s: %v", entrypoint, err)
		}
		if !exists {
			t.Errorf("DistSources has no source for @s4wave/web/%s", entrypoint)
		}
	}
}

// TestManifestEntrypointsServeRuntimeImports checks that every runtime
// @s4wave/web import in app/ and plugin/ resolves to a declared entrypoint.
// Those plugins exclude @s4wave/web and load it from the spacewave-web
// bundle, which serves only the declared entrypoints: a file directly in a
// declared directory, or a declared file. Any other subpath is a 404 at
// runtime, which no typecheck or unit test sees.
func TestManifestEntrypointsServeRuntimeImports(t *testing.T) {
	// Index the declared entrypoints by subpath.
	declared := make(map[string]struct{})
	for _, entrypoint := range manifestWebEntrypoints(t) {
		declared[entrypoint] = struct{}{}
	}

	// Match value imports, side-effect imports and dynamic imports. A
	// type-only import is erased at build time, so the pattern captures the
	// type keyword to skip it.
	importPattern := regexp.MustCompile(`(?:\b(?:import|export)(\s+type)?\s[^'"]*?\bfrom\s*|\bimport\s*\(?\s*)['"]@s4wave/web/([^'"]+)['"]`)

	// Walk the runtime sources of the plugins that import the bundle.
	for _, root := range []string{"../app", "../plugin"} {
		err := fs.WalkDir(os.DirFS(root), ".", func(name string, entry fs.DirEntry, walkErr error) error {
			// Skip dependency trees and test sources.
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				if name == "node_modules" || strings.HasPrefix(entry.Name(), ".") && name != "." {
					return fs.SkipDir
				}
				return nil
			}
			if !isRuntimeSource(name) {
				return nil
			}

			// Check each imported subpath against the declared entrypoints.
			source, err := os.ReadFile(path.Join(root, name))
			if err != nil {
				return err
			}
			for _, match := range importPattern.FindAllSubmatch(source, -1) {
				if len(match[1]) != 0 {
					continue
				}
				subpath := string(match[2])
				if !webImportServed(declared, subpath) {
					t.Errorf("%s imports @s4wave/web/%s, which no @s4wave/web entrypoint in bldr.star serves; declare its directory or file there", path.Join(root, name), subpath)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// manifestWebEntrypoints returns the @s4wave/web entrypoints declared in
// bldr.star without their leading "./".
func manifestWebEntrypoints(t *testing.T) []string {
	// Read the build manifest that declares the web entrypoints.
	manifest, err := os.ReadFile("../bldr.star")
	if err != nil {
		t.Fatal(err)
	}

	// Extract the entrypoint list from the web package declaration.
	const marker = `web_pkg("@s4wave/web", entrypoints=[`
	start := strings.Index(string(manifest), marker)
	if start == -1 {
		t.Fatalf("bldr.star does not contain %q", marker)
	}
	surface := string(manifest)[start+len(marker):]
	before, _, ok := strings.Cut(surface, "])")
	if !ok {
		t.Fatal("@s4wave/web entrypoint list is not terminated")
	}

	// Parse entrypoint tokens while ignoring the manifest separators.
	entrypoints := strings.FieldsFunc(before, func(r rune) bool {
		switch r {
		case '"', ',', ' ', '\n', '\r', '\t':
			return true
		default:
			return false
		}
	})
	if len(entrypoints) == 0 {
		t.Fatal("@s4wave/web has no entrypoints")
	}
	for i, entrypoint := range entrypoints {
		entrypoints[i] = strings.TrimPrefix(entrypoint, "./")
	}
	return entrypoints
}

// webImportServed reports whether the spacewave-web bundle serves an
// @s4wave/web subpath. bldr/web/pkg resolves a declared directory to its
// index and the files directly in it, and a declared file to itself. Asset
// imports such as images and stylesheets go through the bundler, not the
// package bundle, so they always pass.
func webImportServed(declared map[string]struct{}, subpath string) bool {
	ext := path.Ext(subpath)
	if ext != "" && ext != ".js" {
		return true
	}
	module := strings.TrimSuffix(subpath, ".js")
	if _, ok := declared[module]; ok {
		return true
	}
	_, ok := declared[path.Dir(module)]
	return ok
}

func isRuntimeSource(name string) bool {
	if !strings.HasSuffix(name, ".ts") && !strings.HasSuffix(name, ".tsx") {
		return false
	}
	return !isDistTestSource(name) && !strings.HasSuffix(name, ".d.ts")
}

// TestDistSourcesAreClosed checks that every local import of an embedded
// source resolves to an embedded source. .githooks/check-dist-closure.ts
// mirrors the check over the go:embed patterns, so the commit hook catches a
// missing embed line without a Go build. Change both together.
func TestDistSourcesAreClosed(t *testing.T) {
	importPattern, err := regexp.Compile(`(?m)(?:\bfrom\s*|\bimport\s*(?:\(\s*)?|@import\s*)["']([^"']+)["']`)
	if err != nil {
		t.Fatal(err)
	}

	sources := []struct {
		prefix string
		fsys   fs.FS
	}{
		{fsys: spacewave.DistSources},
		{prefix: "web", fsys: DistSources},
	}
	for _, sourceFS := range sources {
		// Inspect each embedded source and its local imports.
		err = fs.WalkDir(sourceFS.fsys, ".", func(name string, entry fs.DirEntry, walkErr error) error {
			// Propagate directory traversal errors.
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			if isDistTestSource(name) {
				t.Errorf("DistSources includes test source %s", name)
			}
			if !isDistSource(name) {
				return nil
			}

			// Resolve imports relative to the embedded source file.
			source, err := fs.ReadFile(sourceFS.fsys, name)
			if err != nil {
				return err
			}
			sourceName := path.Join(sourceFS.prefix, name)
			for _, match := range importPattern.FindAllSubmatch(source, -1) {
				target, local := embeddedImportTarget(sourceName, string(match[1]))
				if !local {
					continue
				}

				exists, err := embeddedSourceExists(target)
				if err != nil {
					return err
				}
				if !exists {
					t.Errorf("%s imports source %s, which is not embedded; add it to the go:embed list in the dist.go that owns its directory", sourceName, match[1])
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func embeddedImportTarget(source, importPath string) (string, bool) {
	const prefix = "@s4wave/"

	switch {
	case strings.HasPrefix(importPath, prefix):
		return strings.TrimPrefix(importPath, prefix), true
	case strings.HasPrefix(importPath, "."):
		return path.Clean(path.Join(path.Dir(source), importPath)), true
	default:
		return "", false
	}
}

func embeddedSourceExists(target string) (bool, error) {
	// Select the embedded filesystem that owns this import.
	var fsys fs.FS = spacewave.DistSources
	if strings.HasPrefix(target, "bldr/") {
		fsys = bldr.DistSources
		target = strings.TrimPrefix(target, "bldr/")
	} else if target == "web" {
		fsys = DistSources
		target = "."
	} else if strings.HasPrefix(target, "web/") {
		fsys = DistSources
		target = strings.TrimPrefix(target, "web/")
	}

	// Expand the import into supported source-file candidates.
	var candidates []string
	switch path.Ext(target) {
	case ".js":
		base := strings.TrimSuffix(target, ".js")
		candidates = []string{base + ".ts", base + ".tsx"}
	case ".ts", ".tsx", ".css":
		candidates = []string{target}
	case "":
		candidates = []string{
			target + ".ts",
			target + ".tsx",
			path.Join(target, "index.ts"),
			path.Join(target, "index.tsx"),
		}
	default:
		candidates = []string{target}
	}

	// Return when any candidate resolves to a regular file.
	for _, candidate := range candidates {
		entry, err := fs.Stat(fsys, candidate)
		if err == nil {
			return !entry.IsDir(), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

func embeddedEntrypointSource(entrypoint string) (bool, error) {
	// Check the direct source-file forms first.
	for _, ext := range []string{".ts", ".tsx", ".css"} {
		_, err := fs.Stat(DistSources, entrypoint+ext)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}

	// Check directory entrypoints for at least one embedded source.
	entries, err := fs.ReadDir(DistSources, entrypoint)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && isDistSource(name) && !isDistTestSource(name) {
			return true, nil
		}
	}
	return false, nil
}

func isDistSource(name string) bool {
	return strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".tsx") || strings.HasSuffix(name, ".css")
}

func isDistTestSource(name string) bool {
	return strings.HasSuffix(name, ".test.ts") || strings.HasSuffix(name, ".test.tsx")
}
