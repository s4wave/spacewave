//go:build !js

// Package protocmanifest rejects a stale protobuf manifest hash.
//
// bun run gen records a hash of each package's tracked .proto files in
// .protoc-manifest.json. A schema edit that does not change generated output
// still changes that hash. Check fails when the recorded hash does not match
// the files, and names bun run gen as the command that regenerates it.
package protocmanifest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aperturerobotics/common/protogen"
	"github.com/pkg/errors"
)

// regenCommand is the repository command that rewrites the manifest hash.
const regenCommand = "bun run gen"

// Check reports when .protoc-manifest.json does not match the tracked .proto
// files of the default generate run. moduleDir is the directory that holds
// go.mod and the manifest. A nil error means the recorded hashes match.
func Check(moduleDir string) error {
	// Resolve the module root so discovery and hashing share one directory.
	moduleDir, err := filepath.Abs(moduleDir)
	if err != nil {
		return errors.Wrap(err, "resolve module directory")
	}

	// Identify the generate run bun run gen writes from this module.
	runKey, modulePath, err := defaultRunKey(moduleDir)
	if err != nil {
		return err
	}

	// Load the manifest and require that run's inventory.
	cache, err := protogen.LoadCache(filepath.Join(moduleDir, protogen.DefaultCacheFile))
	if err != nil {
		return errors.Wrap(err, "load "+protogen.DefaultCacheFile)
	}
	run := cache.Runs[runKey]
	if run == nil || run.Packages == nil {
		return errors.Errorf("%s has no entry for the default generate run; run %s", protogen.DefaultCacheFile, regenCommand)
	}

	// Discover the tracked schemas that run hashes.
	files, err := protogen.DiscoverProtoFiles(moduleDir, protogen.NewConfig().Targets, nil)
	if err != nil {
		return errors.Wrap(err, "discover proto files")
	}

	// Compare each package with the hash the manifest records.
	stale, err := mismatchedPackages(moduleDir, modulePath, run, files)
	if err != nil {
		return err
	}
	if len(stale) == 0 {
		return nil
	}
	return errors.Errorf("%s does not match tracked .proto files for %s; run %s", protogen.DefaultCacheFile, strings.Join(stale, ", "), regenCommand)
}

// defaultRunKey identifies the manifest run bun run gen writes from moduleDir.
// It matches protogen's run key for a generate from the module root: the
// module path, the project's generate languages, and the default "./*.proto"
// targets. The project path is "." because bun run gen runs in the module root.
func defaultRunKey(moduleDir string) (string, string, error) {
	// Read the module path and the languages package.json selects.
	cfg := protogen.NewConfig()
	cfg.ProjectDir = moduleDir
	modulePath, err := protogen.GetGoModule(moduleDir)
	if err != nil {
		return "", "", errors.Wrap(err, "read go.mod")
	}
	langs, err := cfg.GetLanguages()
	if err != nil {
		return "", "", errors.Wrap(err, "read generate languages")
	}

	// Hash the same selection the generator uses as its run key.
	key := protogen.HashProtocFlags([]string{
		modulePath,
		".",
		strings.Join(langs.Names(), ","),
		protogen.HashProtocFlags(cfg.Targets, ""),
		protogen.HashProtocFlags(cfg.Exclude, ""),
	}, "")
	return key, modulePath, nil
}

// mismatchedPackages returns package keys whose recorded hash or proto list
// differs from the tracked files, and run entries whose sources are gone.
func mismatchedPackages(moduleDir, modulePath string, run *protogen.RunCache, files []string) ([]string, error) {
	// Group tracked schemas by directory in discovery order.
	byDir := make(map[string][]string)
	seen := make(map[string]struct{}, len(files))
	for _, file := range files {
		dir := filepath.Dir(file)
		byDir[dir] = append(byDir[dir], file)
		seen[protogen.GetPackageKey(modulePath, file)] = struct{}{}
	}

	// Ask the generator whether each discovered package still matches.
	stale := make([]string, 0)
	for _, group := range byDir {
		pkg := protogen.GetPackageKey(modulePath, group[0])
		needs, err := run.NeedsRegeneration(pkg, group, moduleDir, run.ProtocFlagsHash, run.ToolVersions, false)
		if err != nil {
			return nil, errors.Wrap(err, "hash "+pkg)
		}
		if needs {
			stale = append(stale, pkg)
		}
	}

	// A deleted schema stays recorded until generate runs.
	for pkg, info := range run.Packages {
		if _, ok := seen[pkg]; ok {
			continue
		}
		if protoFilesExist(info, moduleDir) {
			continue
		}
		stale = append(stale, pkg)
	}
	slices.Sort(stale)
	return stale, nil
}

// protoFilesExist reports whether any recorded proto file is still on disk.
// A generate run keeps such an entry, so the check must not reject it.
func protoFilesExist(info *protogen.PackageInfo, moduleDir string) bool {
	if info == nil {
		return false
	}
	for _, file := range info.ProtoFiles {
		if _, err := os.Stat(filepath.Join(moduleDir, file)); err == nil {
			return true
		}
	}
	return false
}
