//go:build !js

package web_runtime_wasm_build

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/bldr/distpath"
	"github.com/s4wave/spacewave/bldr/util/gocompiler"
	bldr_web_bundler_rolldown "github.com/s4wave/spacewave/bldr/web/bundler/rolldown"
	entrypoint_browser_bundle "github.com/s4wave/spacewave/bldr/web/entrypoint/browser/bundle"
	"github.com/sirupsen/logrus"
)

// webRuntimeWasmDir is the repo sub-dir for the web runtime wasm entrypoint.
const webRuntimeWasmDir = "web/runtime/wasm"

// validWasmSuffixes are the set of allowed .wasm suffixes.
var validWasmSuffixes = []string{
	".wasm",
	// js decompression stream
	".wasm.gz",

	// go brotli decoder
	// NOTE: The bundle does not include go-brotli-decoder.
	// See: github.com/s4wave/spacewave/db/unixfs/access/http/ext
	// The .wasm.br extension can be enabled if using the Ext version.
	// ".wasm.br",
}

// HasValidWasmExtension checks if the path has a valid wasm extension.
func HasValidWasmExtension(filePath string) bool {
	return slices.ContainsFunc(validWasmSuffixes, func(sfx string) bool {
		return strings.HasSuffix(filePath, sfx)
	})
}

// BuildWebWasmPluginScript builds the web plugin runtime entrypoint script.
//
// outPath should have a .mjs suffix.
// entrypointPath should be foo.wasm (relative to script location).
func BuildWebWasmPluginScript(ctx context.Context, le *logrus.Entry, bldrDistRoot, outPath, entrypointPath string, minify, sourcemaps bool) ([]string, error) {
	// Require a supported Wasm entrypoint before preparing the plugin bundle.
	if !HasValidWasmExtension(entrypointPath) {
		if entrypointPath == "" {
			entrypointPath = "<empty>"
		}
		return nil, errors.Errorf("plugin-wasm: entrypoint path must end in %s: %s", strings.Join(validWasmSuffixes, " or "), entrypointPath)
	}

	// Locate Go's Wasm execution shim.
	wasmExecFile, err := gocompiler.GetWasmExecPath(ctx, le)
	if err != nil {
		return nil, err
	}

	// Configure the plugin entrypoint output and source map mode.
	le.Infof("building plugin-wasm.ts to %v", filepath.Base(outPath))
	outputRoot := filepath.Dir(outPath)
	outputName := filepath.Base(outPath)
	entrypointName := strings.TrimSuffix(outputName, filepath.Ext(outputName))
	sourceMap := "none"
	if sourcemaps {
		sourceMap = "both"
	}

	// Bundle the Wasm plugin wrapper with Go's wasm_exec.js shim.
	result, err := bldr_web_bundler_rolldown.Build(
		ctx,
		le,
		outputRoot,
		bldrDistRoot,
		&bldr_web_bundler_rolldown.BuildRequest{
			WorkingDir:   outputRoot,
			SourceRoot:   bldrDistRoot,
			OutputRoot:   outputRoot,
			BldrDistRoot: bldrDistRoot,
			Entrypoints: []*bldr_web_bundler_rolldown.Entrypoint{{
				Name:      entrypointName,
				InputPath: distpath.Resolve(bldrDistRoot, webRuntimeWasmDir, "plugin-wasm.ts"),
			}},
			Format:         "es",
			Platform:       "browser",
			Target:         "es2024",
			EntryFileNames: outputName,
			ChunkFileNames: "[name]-[hash].mjs",
			AssetFileNames: "[name]-[hash][extname]",
			Sourcemap:      sourceMap,
			Minify:         minify,
			TreeShaking:    true,
			Banner:         entrypoint_browser_bundle.DefaultBanner()["js"],
			Defines: map[string]string{
				"BLDR_IS_BROWSER":        "true",
				"BLDR_IS_PLUGIN":         "true",
				"BLDR_PLUGIN_ENTRYPOINT": strconv.Quote(entrypointPath),
			},
			Loaders: map[string]string{".wasm": "asset"},
			Inject:  []string{wasmExecFile},
		},
	)
	if err != nil {
		return nil, err
	}

	// Verify the bundler emitted the requested plugin entrypoint filename.
	if result.GetEntrypointOutputs()[entrypointName] != outputName {
		return nil, errors.Errorf("Wasm runtime output is %q, expected %q", result.GetEntrypointOutputs()[entrypointName], outputName)
	}

	return slices.Clone(result.GetInputs()), nil
}
