//go:build !js

package bldr_plugin_compiler_go

import (
	"flag"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	vardef "github.com/s4wave/spacewave/bldr/plugin/vardef"
	"github.com/sirupsen/logrus"
)

// AssetHrefTag is the comment tag used for getting paths to assets.
const AssetHrefTag = "bldr:asset:href"

// AssetHrefArgs are arguments parsed from a bldr:asset:href directive.
type AssetHrefArgs struct {
	// AssetPath is the relative path to the location in the assets fs.
	AssetPath string
}

// BuildFlagSet builds the set of flags for the args.
func (a *AssetHrefArgs) BuildFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet(AssetHrefTag, flag.ContinueOnError)
	// NOTE: The flag set has no extra flags.
	return fs
}

// ParseAssetHrefComments parses the bldr:asset:ref comments for a variable.
//
// If no bldr:asset:href prefix is found, returns nil, false, nil.
func ParseAssetHrefComments(values []string, spec *ast.ValueSpec) (*AssetHrefArgs, bool, error) {
	// Parse the asset URL directive arguments from the variable comments.
	args, found, err := CombineShellComments(AssetHrefTag, values)
	if err != nil || !found {
		return nil, found, err
	}

	// Require a string variable to hold the asset URL.
	typeStr := types.ExprString(spec.Type)
	if typeStr != "string" {
		return nil, true, errors.Errorf("bldr:asset: expected string variable type but got %s", typeStr)
	}

	// Require one asset path argument for the URL.
	outArgs := &AssetHrefArgs{}
	fs := outArgs.BuildFlagSet()
	if err := fs.Parse(args); err != nil {
		return nil, true, err
	}
	narg := fs.NArg()
	if narg != 1 {
		return nil, true, errors.Errorf("expected 1 args but got %d: expected %s asset-path", narg, AssetHrefTag)
	}

	// Require an asset path relative to the asset root.
	assetPath := fs.Arg(narg - 1)
	if filepath.IsAbs(assetPath) {
		return nil, true, errors.Errorf("to path must be relative: %s", assetPath)
	}

	return &AssetHrefArgs{AssetPath: assetPath}, true, nil
}

// FindAssetHrefVariables searches for bldr:asset:href comments.
func (a *Analysis) FindAssetHrefVariables(codeFiles map[string][]*ast.File) (map[string](map[string]*AssetHrefArgs), error) {
	return FindTagComments(AssetHrefTag, a.fset, codeFiles, ParseAssetHrefComments)
}

// BuildDefAssetHrefs builds the list of go variable defs for the given code files.
// This processes variables marked with bldr:asset:href comments to generate
// URLs to assets. Unlike BuildDefAssets, this doesn't copy files but creates
// references to existing assets.
func BuildDefAssetHrefs(
	le *logrus.Entry,
	codeFiles map[string][]*ast.File,
	fset *token.FileSet,
	pkgs map[string](map[string]*AssetHrefArgs),
	outAssetsPath string,
	pluginID string,
	isRelease bool,
) ([]*vardef.PluginVar, error) {
	var defs []*vardef.PluginVar
	for pkgImportPath, pkgVars := range pkgs {
		pkgCodeFiles := codeFiles[pkgImportPath]
		if len(pkgCodeFiles) == 0 {
			return nil, errors.Errorf("failed to find corresponding ast.File for package: %s", pkgImportPath)
		}
		for pkgVar, assetArgs := range pkgVars {
			_, destPathRel, err := resolveWithinDir(outAssetsPath, assetArgs.AssetPath)
			if err != nil {
				return nil, err
			}

			defs = append(defs, vardef.NewPluginVar(
				pkgImportPath,
				pkgVar,
				&vardef.PluginVar_StringValue{
					StringValue: bldr_plugin.PluginAssetHTTPPath(pluginID, destPathRel),
				},
			))
		}
	}

	return defs, nil
}

// resolveWithinDir joins relPath beneath baseDir and rejects any absolute path
// or traversal outside baseDir, including sibling prefixes like ../assets-evil.
func resolveWithinDir(baseDir, relPath string) (string, string, error) {
	// Reject absolute paths before joining against baseDir.
	if filepath.IsAbs(relPath) {
		return "", "", errors.Errorf("path must be child of current dir: %s", relPath)
	}

	// Verify the cleaned target stays within baseDir via relative path check.
	baseClean := filepath.Clean(baseDir)
	joined := filepath.Join(baseClean, relPath)
	rel, err := filepath.Rel(baseClean, joined)
	if err != nil {
		return "", "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", errors.Errorf("path must be child of current dir: %s", relPath)
	}
	return joined, filepath.ToSlash(rel), nil
}
