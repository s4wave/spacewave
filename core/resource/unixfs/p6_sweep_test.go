package resource_unixfs

import (
	"math"
	"strconv"
	"testing"

	"github.com/go-git/go-billy/v6/memfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
)

func TestFSHandleResourceReadAtRejectsNegativeOffset(t *testing.T) {
	res := NewFSHandleResource(nil)
	for _, off := range []int64{-1, -100, math.MinInt64} {
		resp, err := res.ReadAt(t.Context(), &s4wave_unixfs.HandleReadAtRequest{
			Offset: off,
			Length: 0,
		})
		if err == nil {
			t.Fatalf("ReadAt(offset=%d) succeeded with resp=%+v, want error", off, resp)
		}
	}
}

func makeSubdirsHandle(tb testing.TB, n int) (*unixfs.FSHandle, []string) {
	tb.Helper()
	fs := memfs.New()
	names := make([]string, n)
	for i := range n {
		name := "dir-" + strconv.Itoa(i)
		names[i] = name
		if err := fs.MkdirAll(name, 0o755); err != nil {
			tb.Fatal(err)
		}
	}
	cursor := unixfs_billy.NewBillyFSCursor(fs, "/")
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(handle.Release)
	return handle, names
}

func BenchmarkWatchFilesDirChildLookupScaling(b *testing.B) {
	for _, n := range []int{200, 2000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			handle, names := makeSubdirsHandle(b, n)
			dir, err := scanWatchFilesDir(b.Context(), handle, nil, []string{".txt"})
			if err != nil {
				b.Fatal(err)
			}
			b.ResetTimer()
			for b.Loop() {
				for _, name := range names {
					if dir.child(name) == nil {
						b.Fatal("missing child")
					}
				}
			}
		})
	}
}

func BenchmarkEventScanDirChildLookupScaling(b *testing.B) {
	for _, n := range []int{200, 2000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			handle, names := makeSubdirsHandle(b, n)
			dir, _, err := scanEventDir(b.Context(), handle, nil, "", eventPathFilter{})
			if err != nil {
				b.Fatal(err)
			}
			b.ResetTimer()
			for b.Loop() {
				for _, name := range names {
					if dir.child(name) == nil {
						b.Fatal("missing child")
					}
				}
			}
		})
	}
}
