//go:build !js && !tinygo

package space_exec

import (
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/sdk/app/stylecompile"
)

const (
	// maxStyleSourceFiles caps the number of local files scanned for utility classes.
	maxStyleSourceFiles = 256
	// maxStyleSourceBytes caps the total source bytes scanned for utility classes.
	maxStyleSourceBytes = 4 << 20
)

// relativeImportPattern matches static relative ES import/export specifiers.
var relativeImportPattern = regexp.MustCompile(`(?:from|import)\s*\(?\s*['"](\.[^'"]+)['"]`)

// buildSpaceAppViewWrapper generates the virtual view entrypoint that applies
// the build-chosen style scope and compiled stylesheet around view.tsx.
func buildSpaceAppViewWrapper(scopeAttr, scopedCSS string) string {
	// Emit the wrapper module with RFC 8259 escaped scopeAttr and css literals.
	var out []byte
	out = append(out, "import { withViewStyle } from 'spacewave/view'\nimport View from './view.tsx'\nexport default withViewStyle(View, { scopeAttr: "...)
	out = stylecompile.AppendJSONString(out, scopeAttr)
	out = append(out, ", css: "...)
	out = stylecompile.AppendJSONString(out, scopedCSS)
	out = append(out, " })\n"...)
	return string(out)
}

// collectViewStyleSources reads entryPath and any relative modules it imports
// inside fsys, ignoring bare imports and enforcing file and byte bounds.
func collectViewStyleSources(fsys fs.FS, entryPath string) ([][]byte, error) {
	// Walk reachable relative files within the folder in deterministic BFS order.
	visited := make(map[string]struct{})
	queue := []string{path.Clean(entryPath)}
	var sources [][]byte
	totalBytes := 0

	// Read each queued source file and enqueue any local relative imports it names.
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if _, seen := visited[current]; seen {
			continue
		}
		if len(visited) >= maxStyleSourceFiles {
			return nil, errors.Errorf("view style scan exceeded %d files", maxStyleSourceFiles)
		}
		visited[current] = struct{}{}

		// Read the file when it exists inside the folder and enforce the byte cap.
		data, err := fs.ReadFile(fsys, current)
		if err != nil {
			if current == path.Clean(entryPath) {
				return nil, err
			}
			continue
		}
		totalBytes += len(data)
		if totalBytes > maxStyleSourceBytes {
			return nil, errors.Errorf("view style scan exceeded %d bytes", maxStyleSourceBytes)
		}
		sources = append(sources, data)

		// Enqueue local relative imports resolved against current's directory.
		dir := path.Dir(current)
		for _, match := range relativeImportPattern.FindAllSubmatch(data, -1) {
			spec := string(match[1])
			if resolved, ok := resolveLocalStyleSource(fsys, dir, spec); ok {
				if _, seen := visited[resolved]; !seen {
					queue = append(queue, resolved)
				}
			}
		}
	}
	return sources, nil
}

// resolveLocalStyleSource resolves a relative import specifier to an existing
// file inside fsys, supporting TypeScript .js/.jsx rewrites and directory index files.
func resolveLocalStyleSource(fsys fs.FS, dir, spec string) (string, bool) {
	// Build candidate relative paths inside the folder without escaping root.
	base := path.Clean(path.Join(dir, spec))
	if !fs.ValidPath(base) {
		return "", false
	}
	candidates := []string{base}
	for _, ext := range []string{".tsx", ".ts", ".jsx", ".js", ".mts", ".mjs"} {
		candidates = append(candidates, base+ext)
	}
	switch path.Ext(base) {
	case ".js", ".jsx":
		stem := strings.TrimSuffix(base, path.Ext(base))
		candidates = append(candidates, stem+".tsx", stem+".ts")
	case ".mjs":
		stem := strings.TrimSuffix(base, path.Ext(base))
		candidates = append(candidates, stem+".mts")
	}
	for _, ext := range []string{".tsx", ".ts", ".jsx", ".js"} {
		candidates = append(candidates, path.Join(base, "index"+ext))
	}

	// Return the first candidate that exists as a regular file.
	for _, cand := range candidates {
		if info, err := fs.Stat(fsys, cand); err == nil && !info.IsDir() {
			return cand, true
		}
	}
	return "", false
}
