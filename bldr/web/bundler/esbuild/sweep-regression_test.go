package bldr_web_bundler_esbuild

import (
	"strconv"
	"testing"

	bldr_esbuild_build "github.com/s4wave/spacewave/bldr/web/bundler/esbuild/build"
)

func TestBuildEsbuildOutputMetasHandlesNilMetafile(t *testing.T) {
	t.Parallel()

	// Passing a nil metafile must return nil cleanly instead of panicking.
	if got := BuildEsbuildOutputMetas(nil, nil); got != nil {
		t.Fatalf("BuildEsbuildOutputMetas(nil, nil) = %v, want nil", got)
	}
}

func BenchmarkBuildEsbuildOutputMetasScale(b *testing.B) {
	for _, n := range []int{100, 1000} {
		meta := &bldr_esbuild_build.EsbuildMetafile{
			Outputs: make(map[string]bldr_esbuild_build.EsbuildMetaFileOutput, n),
		}
		entrypoints := make([]*EsbuildBundleEntrypoint, n)
		for i := range n {
			in := "src/entry-" + strconv.Itoa(i) + ".ts"
			out := "dist/entry-" + strconv.Itoa(i) + ".js"
			meta.Outputs[out] = bldr_esbuild_build.EsbuildMetaFileOutput{
				Bytes:      1024,
				EntryPoint: in,
			}
			entrypoints[i] = &EsbuildBundleEntrypoint{
				EntrypointId: "ep-" + strconv.Itoa(i),
				InputPath:    in,
			}
		}

		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				metas := BuildEsbuildOutputMetas(meta, entrypoints)
				if len(metas) != n {
					b.Fatalf("expected %d metas, got %d", n, len(metas))
				}
			}
		})
	}
}
