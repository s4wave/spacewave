package bldr

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"
)

// distRelativeImport matches the specifier of a static import or export
// ("from './x.js'"), a side-effect import ("import './x.css'") or a dynamic
// import ("import('./x.js')") when it is a relative path.
var distRelativeImport = regexp.MustCompile(`(?:\bfrom|\bimport)\s*\(?\s*['"](\.\.?/[^'"]+)['"]`)

// TestDistSourcesRelativeImportsResolve checks that every relative import in
// an embedded source resolves to a file inside DistSources. SyncDistSources
// and Space plugin builds check DistSources out as its own root, so an import
// that climbs out of bldr/ or names a file the embed list leaves out fails
// only in a release or plugin build. Reach a Spacewave package outside bldr/
// through its @go/github.com/s4wave/spacewave/ path instead.
func TestDistSourcesRelativeImportsResolve(t *testing.T) {
	var broken []string
	err := fs.WalkDir(DistSources, ".", func(slashPath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !isDistScriptSource(slashPath) {
			return nil
		}
		data, err := fs.ReadFile(DistSources, slashPath)
		if err != nil {
			return err
		}
		for _, m := range distRelativeImport.FindAllStringSubmatch(string(data), -1) {
			if !distImportResolves(DistSources, slashPath, m[1]) {
				broken = append(broken, slashPath+": "+m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(broken) != 0 {
		t.Fatalf("embedded sources import files outside DistSources:\n%s", strings.Join(broken, "\n"))
	}
}

// isDistScriptSource reports whether slashPath is a script whose imports a
// bundler resolves.
func isDistScriptSource(slashPath string) bool {
	switch path.Ext(slashPath) {
	case ".ts", ".tsx", ".js", ".mjs":
		return true
	}
	return false
}

// distImportResolves reports whether spec, imported by the embedded file
// from, names a file in fsys. It applies the TypeScript bundler rules the
// dist sources rely on: a .js specifier may name its .ts or .tsx source, and
// an extensionless one may name a module file or a directory index.
func distImportResolves(fsys fs.FS, from, spec string) bool {
	target := path.Join(path.Dir(from), spec)
	if target == ".." || strings.HasPrefix(target, "../") {
		return false
	}
	var candidates []string
	switch ext := path.Ext(target); ext {
	case ".js", ".jsx":
		base := strings.TrimSuffix(target, ext)
		candidates = []string{target, base + ".ts", base + ".tsx", base + ".d.ts"}
	case ".mjs":
		candidates = []string{target, strings.TrimSuffix(target, ext) + ".mts"}
	case ".ts", ".tsx", ".css", ".json", ".wasm", ".html", ".svg", ".png":
		candidates = []string{target}
	default:
		candidates = []string{
			target, target + ".ts", target + ".tsx", target + ".js",
			target + "/index.ts", target + "/index.tsx", target + "/index.js",
		}
	}
	for _, c := range candidates {
		if info, err := fs.Stat(fsys, c); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}
