package spacewave_compose

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	bldr_plugin_compiler_go "github.com/s4wave/spacewave/bldr/plugin/compiler/go"
	bldr_project_starlark "github.com/s4wave/spacewave/bldr/project/starlark"
	web_runtime_goscript_build "github.com/s4wave/spacewave/bldr/web/runtime/goscript/build"
)

// TestGoScriptSharedConsumers proves that spacewave-core serves every package a
// plugin takes from the shared GoScript web package. A consumer imports each
// package outside github.com/s4wave from that web package, and the provider
// publishes only the packages it imports itself, so a package missing there
// stops the plugin's browser worker with a 404 at startup.
func TestGoScriptSharedConsumers(t *testing.T) {
	// Read the plugins' packages and web packages from the shipped project.
	root := filepath.Join("..", "..", "..")
	result, err := bldr_project_starlark.Evaluate(filepath.Join(root, "bldr.star"))
	if err != nil {
		t.Fatal(err)
	}

	// Sort the Go plugins into providers and consumers of the shared package.
	var provided []string
	consumers := make(map[string][]string)
	for id, manifest := range result.Config.GetManifests() {
		if manifest.GetBuilder().GetId() != bldr_plugin_compiler_go.ConfigID {
			continue
		}
		conf := &bldr_plugin_compiler_go.Config{}
		if err := conf.UnmarshalJSON(manifest.GetBuilder().GetConfig()); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		for _, pkg := range conf.GetWebPkgs() {
			if pkg.GetId() != web_runtime_goscript_build.GoScriptSharedWebPkgID {
				continue
			}
			if pkg.GetExclude() {
				consumers[id] = conf.GetGoPkgs()
			} else {
				provided = append(provided, listSharedGoPackages(t, root, conf.GetGoPkgs())...)
			}
		}
	}
	if len(provided) == 0 {
		t.Fatal("no plugin provides the shared GoScript web package")
	}

	// Require every package a consumer imports from the provider.
	for id, goPkgs := range consumers {
		missing := slices.DeleteFunc(listSharedGoPackages(t, root, goPkgs), func(pkg string) bool {
			return slices.Contains(provided, pkg)
		})
		if len(missing) != 0 {
			t.Errorf("%s imports packages the shared GoScript web package lacks; drop the web package from its webPkgs in bldr.star: %v", id, missing)
		}
	}
}

// listSharedGoPackages lists the packages that goPkgs import in a browser
// build and that the shared GoScript web package would serve.
func listSharedGoPackages(t *testing.T, root string, goPkgs []string) []string {
	// List the import closure for the browser target.
	t.Helper()
	cmd := exec.Command("go", append([]string{"list", "-deps"}, goPkgs...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps %v: %v", goPkgs, err)
	}

	// Each plugin bundles its own Spacewave packages.
	return slices.DeleteFunc(strings.Fields(string(out)), func(pkg string) bool {
		return strings.HasPrefix(pkg, "github.com/s4wave/")
	})
}
