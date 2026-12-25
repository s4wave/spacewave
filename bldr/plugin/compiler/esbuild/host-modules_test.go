package esbuild

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
	"github.com/s4wave/spacewave/testbed/reporoot"
)

// TestHostImport checks that each shared import becomes a name the page's
// import map binds.
func TestHostImport(t *testing.T) {
	for specifier, want := range map[string]string{
		"react":                             "react",
		"react/jsx-runtime":                 "react/jsx-runtime",
		"@aptre/bldr-sdk/hooks/useResource": "@aptre/bldr-sdk/hooks/useResource",
		"@s4wave/ui":                        "bldr-web-pkg/@s4wave/web/app-view/kit.mjs",
		"spacewave/view":                    "bldr-web-pkg/@s4wave/web/app-view/index.mjs",
		"@s4wave/web/ui/button.js":          "bldr-web-pkg/@s4wave/web/ui/button.mjs",
		"@s4wave/web/object/object.pb.js":   "bldr-web-pkg/@s4wave/web/object/object.pb.mjs",
		"@s4wave/web":                       "bldr-web-pkg/@s4wave/web/index.mjs",
	} {
		if got := hostImport(specifier); got != want {
			t.Errorf("hostImport(%q) = %q, want %q", specifier, got, want)
		}
	}
}

// TestHostModulesAreServed checks that the app's build publishes every module
// that a Space app's import is bound to.
func TestHostModulesAreServed(t *testing.T) {
	root := reporoot.Must(t)
	project, err := os.ReadFile(filepath.Join(root, "bldr.star"))
	if err != nil {
		t.Fatal(err)
	}
	for name, module := range hostModules {
		// The module's source is a file of the package.
		_, subpath, err := web_pkg.CheckStripWebPkgIdPrefix(module)
		if err != nil {
			t.Fatal(err)
		}
		source := strings.TrimSuffix(subpath, ".js") + ".ts"
		if _, err := os.Stat(filepath.Join(root, "web", source)); err != nil {
			t.Errorf("%s: %v", name, err)
		}

		// The package lists the file, or the directory that holds it.
		file := `"./` + strings.TrimSuffix(source, ".ts") + `"`
		dir := `"./` + path.Dir(source) + `"`
		if !strings.Contains(string(project), file) && !strings.Contains(string(project), dir) {
			t.Errorf("%s: spacewave-web serves neither %s nor %s", name, file, dir)
		}
	}
}
