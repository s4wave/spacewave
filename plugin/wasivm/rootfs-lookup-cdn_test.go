//go:build !js

package wasivm_plugin

import (
	"cmp"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/go-git/go-billy/v6"
	"github.com/s4wave/spacewave/core/cdn"
	cdn_sharedobject "github.com/s4wave/spacewave/core/cdn/sharedobject"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	"github.com/sirupsen/logrus"
)

// cdnLookupDefaultSpace is the production CDN Space that publishes the
// WasiVM images the wizard offers.
const cdnLookupDefaultSpace = "01kpn3x0y79yr94ps1yae206vp"

// cdnLookupRootfs is a root filesystem opened over a fresh mount of a CDN
// Space, as a VM's first run reads it.
type cdnLookupRootfs struct {
	fsys  billy.Filesystem
	mount *cdn_sharedobject.MountedWorld
	rel   func()
}

// rangeStats returns the range requests and response bytes the mount has
// fetched from the CDN.
func (r *cdnLookupRootfs) rangeStats() (uint64, int64) {
	st := r.mount.Store.SnapshotStats()
	return st.RangeRequestCount + st.IndexTailFetchCount, st.RangeResponseBytes + st.IndexTailResponseBytes
}

// openCdnLookupRootfs mounts the CDN Space afresh, so no block is cached, and
// opens the root filesystem of imageKey, or of the first WasiVmImage the Space
// publishes when imageKey is empty. It returns the image key it opened.
func openCdnLookupRootfs(tb testing.TB, spaceID, imageKey string) (*cdnLookupRootfs, string) {
	// Mount the published head of the Space with a cold transport.
	ctx := tb.Context()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.WarnLevel)
	mw, err := cdn_sharedobject.MountWorld(ctx, le, nil, cdn.BaseURL(), spaceID)
	if err != nil {
		tb.Fatal(err)
	}

	// Pick the image when none was named.
	if imageKey == "" {
		lister, ok := mw.WorldState.(world_types.ObjectTypeLister)
		if !ok {
			mw.Release()
			tb.Fatal("the CDN World cannot list objects by type: set WASIVM_CDN_IMAGE_KEY")
		}
		keys, err := world_types.ListObjectsWithType(ctx, lister, s4wave_vm.WasiVmImageTypeID)
		if err != nil || len(keys) == 0 {
			mw.Release()
			tb.Fatalf("list WasiVM images in %s: %v (%d found)", spaceID, err, len(keys))
		}
		slices.Sort(keys)
		imageKey = keys[0]
	}

	// Open the image's root filesystem as a VM would.
	key, ok, err := world.LookupGraphObjectKey(ctx, mw, imageKey, string(s4wave_vm.PredWasiVmImageRootfs))
	if err == nil && !ok {
		mw.Release()
		tb.Fatalf("image %s has no root filesystem edge", imageKey)
	}
	if err != nil {
		mw.Release()
		tb.Fatal(err)
	}
	fsys, rel, err := openRootfs(ctx, le, &rootfsSource{ws: mw, key: key, release: mw.Release})
	if err != nil {
		tb.Fatal(err)
	}
	return &cdnLookupRootfs{fsys: fsys, mount: mw, rel: rel}, imageKey
}

// BenchmarkRootfsLookupCdn measures path lookups through a VM's root
// filesystem read from the published CDN Space. Each cold iteration mounts the
// Space afresh, so every block the operation needs is fetched over the
// network; the warm cases repeat the operation on one mount. It reports the
// range requests and bytes each cold operation fetched. read-large reads the
// program directory's largest file whole, the bulk read an exec does.
//
// Set WASIVM_CDN_BENCH=1 to run it; WASIVM_CDN_SPACE_ID and
// WASIVM_CDN_IMAGE_KEY select the Space and image (default: the production
// images Space and its first WasiVmImage). Run with -benchtime=Nx.
func BenchmarkRootfsLookupCdn(b *testing.B) {
	// Require the opt in, since the benchmark reads from the CDN.
	if os.Getenv("WASIVM_CDN_BENCH") != "1" {
		b.Skip("set WASIVM_CDN_BENCH=1 to read the published root filesystem from the CDN")
	}
	spaceID := cmp.Or(strings.TrimSpace(os.Getenv("WASIVM_CDN_SPACE_ID")), cdnLookupDefaultSpace)
	imageKey := strings.TrimSpace(os.Getenv("WASIVM_CDN_IMAGE_KEY"))

	// Choose the largest of the usual program directories and a file in it.
	probe, imageKey := openCdnLookupRootfs(b, spaceID, imageKey)
	var dir string
	var names []string
	for _, d := range []string{"/usr/bin", "/bin", "/sbin", "/usr/sbin"} {
		ents, err := probe.fsys.ReadDir(d)
		if err != nil || len(ents) <= len(names) {
			continue
		}
		dir, names = d, names[:0]
		for _, ent := range ents {
			names = append(names, ent.Name())
		}
	}
	if dir == "" {
		probe.rel()
		b.Fatal("the root filesystem has no program directory")
	}
	hit := path.Join(dir, names[len(names)/2])

	// Choose the directory's largest regular file for the bulk read.
	var large string
	var largeSize int64
	for _, name := range names {
		fi, err := probe.fsys.Lstat(path.Join(dir, name))
		if err == nil && fi.Mode().IsRegular() && fi.Size() > largeSize {
			large, largeSize = path.Join(dir, name), fi.Size()
		}
	}
	probe.rel()
	b.Logf("space %s image %s: %s holds %d entries, hit %s, largest %s (%d bytes)", spaceID, imageKey, dir, len(names), hit, large, largeSize)

	// The operations each case runs.
	ops := []struct {
		name  string
		bytes int64
		op    func(fsys billy.Filesystem) error
	}{
		{"lstat-hit", 0, func(fsys billy.Filesystem) error {
			_, err := fsys.Lstat(hit)
			return err
		}},
		{"lstat-miss", 0, func(fsys billy.Filesystem) error {
			_, _ = fsys.Lstat(path.Join(dir, "nosuch"))
			return nil
		}},
		{"readdir-info", 0, func(fsys billy.Filesystem) error {
			ents, err := fsys.ReadDir(dir)
			if err != nil {
				return err
			}
			for _, ent := range ents {
				if _, err := ent.Info(); err != nil {
					return err
				}
			}
			return nil
		}},
		{"read-large", largeSize, func(fsys billy.Filesystem) error {
			f, err := fsys.Open(large)
			if err != nil {
				return err
			}
			defer f.Close()
			n, err := io.Copy(io.Discard, f)
			if err == nil && n != largeSize {
				err = io.ErrUnexpectedEOF
			}
			return err
		}},
	}

	// Cold: a fresh mount per operation, opened outside the timer.
	for _, o := range ops {
		b.Run("cold-"+o.name, func(b *testing.B) {
			b.SetBytes(o.bytes)
			var reqs uint64
			var bytes int64
			for b.Loop() {
				b.StopTimer()
				r, _ := openCdnLookupRootfs(b, spaceID, imageKey)
				r0, b0 := r.rangeStats()
				b.StartTimer()
				if err := o.op(r.fsys); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				r1, b1 := r.rangeStats()
				reqs, bytes = reqs+r1-r0, bytes+b1-b0
				r.rel()
				b.StartTimer()
			}
			b.ReportMetric(float64(reqs)/float64(b.N), "ranges/op")
			b.ReportMetric(float64(bytes)/float64(b.N)/1024, "KiB/op")
		})
	}

	// Warm: one mount, after the operation has run once.
	for _, o := range ops {
		b.Run("warm-"+o.name, func(b *testing.B) {
			b.SetBytes(o.bytes)
			r, _ := openCdnLookupRootfs(b, spaceID, imageKey)
			defer r.rel()
			if err := o.op(r.fsys); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				if err := o.op(r.fsys); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
