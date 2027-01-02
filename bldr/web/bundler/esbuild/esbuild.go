package bldr_web_bundler_esbuild

import (
	"errors"
	"slices"
	"strings"

	bldr_esbuild_build "github.com/s4wave/spacewave/bldr/web/bundler/esbuild/build"
)

// BuildEsbuildOutputMetas builds output metadata from the meta file.
func BuildEsbuildOutputMetas(metaFile *bldr_esbuild_build.EsbuildMetafile, entrypoints []*EsbuildBundleEntrypoint) []*EsbuildOutputMeta {
	// Return nil when the metafile is absent or contains no outputs.
	if metaFile == nil || len(metaFile.Outputs) == 0 {
		return nil
	}

	// Index entrypoints by input path once so output matching stays O(1) per output.
	entrypointByPath := make(map[string]*EsbuildBundleEntrypoint, len(entrypoints))
	for _, entrypoint := range entrypoints {
		if entrypoint == nil {
			continue
		}
		inputPath := entrypoint.GetInputPath()
		if _, exists := entrypointByPath[inputPath]; !exists {
			entrypointByPath[inputPath] = entrypoint
		}
	}

	// Project each output and its optional CSS bundle into sorted metadata.
	metas := make([]*EsbuildOutputMeta, 0, len(metaFile.Outputs))
	files := make([]string, 0, 2)
	for outputPath, outputFile := range metaFile.Outputs {
		// reset files to [outputPath]
		files = files[:1]
		files[0] = outputPath

		// if there is a css bundle add it to files
		cssBundlePath := outputFile.CssBundle
		if cssBundlePath != "" {
			files = append(files, cssBundlePath)
		}

		// match the outputPath to an entrypoint, if any.
		var matchedEntrypoint *EsbuildBundleEntrypoint
		if outputFile.EntryPoint != "" {
			matchedEntrypoint = entrypointByPath[outputFile.EntryPoint]
		}

		// add an output entry for each output path
		for _, file := range files {
			var outputCssBundlePath string
			if file != cssBundlePath {
				outputCssBundlePath = cssBundlePath
			}
			metas = append(metas, &EsbuildOutputMeta{
				Path:           file,
				Length:         uint32(outputFile.Bytes), //nolint:gosec
				CssBundlePath:  outputCssBundlePath,
				EntrypointPath: outputFile.EntryPoint,
				EntrypointId:   matchedEntrypoint.GetEntrypointId(),
			})
		}
	}
	return SortEsbuildOutputMetas(metas)
}

// SortEsbuildOutputMetas sorts and compacts a list of esbuild output meta.
func SortEsbuildOutputMetas(metas []*EsbuildOutputMeta) []*EsbuildOutputMeta {
	slices.SortFunc(metas, func(a, b *EsbuildOutputMeta) int {
		return strings.Compare(a.GetPath(), b.GetPath())
	})
	return slices.CompactFunc(metas, func(a, b *EsbuildOutputMeta) bool {
		return a.GetPath() == b.GetPath()
	})
}

// Validate validates the EsbuildBundleEntrypoint configuration.
func (e *EsbuildBundleEntrypoint) Validate() error {
	if e.GetInputPath() == "" {
		return errors.New("input_path is required")
	}
	return nil
}
