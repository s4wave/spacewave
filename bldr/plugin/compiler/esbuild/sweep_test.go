package esbuild

import (
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aperturerobotics/esbuild/pkg/api"
	js "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
	"github.com/sirupsen/logrus"
)

// TestNewSpaceAppCompilerNilOptsNoPanic verifies NewSpaceAppCompiler handles
// nil ModulesOptions without a nil-pointer dereference.
func TestNewSpaceAppCompilerNilOptsNoPanic(t *testing.T) {
	ctrl, err := NewSpaceAppCompiler(
		t.Context(),
		logrus.NewEntry(logrus.New()),
		nil,
		nil,
		nil,
		&js.Config{},
		1<<20,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error with nil opts: %v", err)
	}
	if ctrl == nil {
		t.Fatal("expected non-nil compiler controller")
	}
}

// BenchmarkModulesExternalLookup measures n vs 10n scaling of external module
// resolution during esbuild compilation when many external packages are configured.
func BenchmarkModulesExternalLookup(b *testing.B) {
	for _, n := range []int{500, 5000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			external := make([]string, n)
			var src strings.Builder
			for i := range n {
				external[i] = "@org/pkg-" + strconv.Itoa(i)
			}
			// Import 200 modules from the tail of the external list so linear
			// scans pay O(n) per import while map lookup stays O(1).
			for i := range 200 {
				idx := n - 1 - (i % 50)
				src.WriteString("import * as m")
				src.WriteString(strconv.Itoa(i))
				src.WriteString(" from \"")
				src.WriteString(external[idx])
				src.WriteString("\";\nconsole.log(m")
				src.WriteString(strconv.Itoa(i))
				src.WriteString(");\n")
			}
			fsys := fstest.MapFS{
				"entry.js": &fstest.MapFile{Data: []byte(src.String())},
			}
			b.ResetTimer()
			for b.Loop() {
				mods := NewModules(b.Context(), fsys, nil, nil, 1<<20, external)
				res := api.Build(api.BuildOptions{
					EntryPoints: []string{"entry.js"},
					Bundle:      true,
					Write:       false,
					Format:      api.FormatESModule,
					Plugins:     []api.Plugin{mods.Plugin()},
				})
				if len(res.Errors) != 0 {
					b.Fatalf("esbuild failed: %v", res.Errors)
				}
			}
		})
	}
}
