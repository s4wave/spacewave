//go:build !js

package fuse

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	cdn_bstore "github.com/s4wave/spacewave/core/cdn/bstore"
	"github.com/s4wave/spacewave/core/cdn/hosting/writer/writertest"
	cdn_mirror "github.com/s4wave/spacewave/core/cdn/mirror"
	cdn_publish "github.com/s4wave/spacewave/core/cdn/publish"
	cdn_sharedobject "github.com/s4wave/spacewave/core/cdn/sharedobject"
	"github.com/s4wave/spacewave/core/release/publisher"
	"github.com/s4wave/spacewave/db/background"
	"github.com/s4wave/spacewave/db/block"
	db_core "github.com/s4wave/spacewave/db/core"
	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// fillTreeKey is the UnixFS object of the fill fixture in its CDN Space.
const fillTreeKey = "fs/mounted-tree"

// fillFixture is a UnixFS tree published to a CDN Space, mounted read-only
// through a counting transport on a core bus.
type fillFixture struct {
	// le is the logger.
	le *logrus.Entry
	// b is the core bus the fill runs on.
	b bus.Bus
	// mounted is the CDN mount every reader shares.
	mounted *cdn_sharedobject.MountedWorld
	// transport carries every CDN request of the mount.
	transport *fillTransport
	// files is the published tree.
	files fstest.MapFS
	// key names the mounted tree: the CDN Space and its root block.
	key string
	// opens counts the fill's opens of the tree.
	opens atomic.Int64
	// openRoots counts the trees the fill opened and has not released.
	openRoots atomic.Int64
}

// newFillFixture publishes a tree of nested directories, files of several
// sizes and a link to a CDN Space, and mounts it on a db core bus.
func newFillFixture(t *testing.T) *fillFixture {
	// Lay out the tree.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	files := fstest.MapFS{
		"bin/tool":           {Data: randomBytes(t, 640<<10), Mode: 0o755},
		"lib/libbig.so":      {Data: randomBytes(t, 1536<<10), Mode: 0o644},
		"etc/config/app.cfg": {Data: randomBytes(t, 3<<10), Mode: 0o644},
		"empty.txt":          {Data: nil, Mode: 0o644},
	}
	for i := range 40 {
		name := path.Join("share", "pkg"+string(rune('a'+i/8)), "doc"+string(rune('a'+i%8))+".txt")
		files[name] = &fstest.MapFile{Data: randomBytes(t, 4<<10), Mode: 0o644}
	}

	// Write it to a local World with a link to the tool.
	lw, err := publisher.OpenLocalWorld(ctx, le, filepath.Join(t.TempDir(), "tree.s4wave"), "fuse-fill", "fuse-fill")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lw.Release)
	writeTree(t, lw, files)

	// Mirror the World to a CDN Space in small packs.
	rig := writertest.NewRig(t)
	_, err = cdn_mirror.MirrorWorld(ctx, lw.Engine, cdn_mirror.Options{
		Publish: cdn_publish.Options{
			Client:      rig.Client(rig.Owner),
			DstSpaceID:  writertest.Space,
			OwnerKeyPem: rig.OwnerPem,
			CdnBaseURL:  rig.PackBase(),
		},
		Uploads:      4,
		MaxPackBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start the core bus, which registers the background controller factory.
	b, _, err := db_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}

	// Mount the CDN Space through a counting transport, pinned to its head.
	transport := &fillTransport{base: http.DefaultTransport}
	mounted, err := cdn_sharedobject.MountWorldWithOptions(ctx, le, b, cdn_bstore.Options{
		CdnBaseURL:         rig.PackBase(),
		RootPointerBaseURL: rig.RootsURL,
		SpaceID:            writertest.Space,
		HttpClient:         &http.Client{Transport: transport},
		PointerTTL:         -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mounted.Release)

	// Name the tree by its Space and root block, as a mount of the pinned
	// revision does.
	f := &fillFixture{le: le, b: b, mounted: mounted, transport: transport, files: files}
	f.key = writertest.Space + "/" + f.rootRef(t).MarshalString()
	return f
}

// writeTree writes files to a new UnixFS object in lw, with bin/link a
// relative link to bin/tool.
func writeTree(t *testing.T, lw *publisher.LocalWorld, files fstest.MapFS) {
	// Open a write transaction.
	ctx := t.Context()
	tx, err := lw.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Write the files and the link.
	ref, err := world.AccessObject(ctx, tx.AccessWorldState, nil, func(bcs *block.Cursor) error {
		if err := unixfs_block.CreateFromFS(ctx, bcs, files, nil); err != nil {
			return err
		}
		tree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if err != nil {
			return err
		}
		link := unixfs_block.NewFSSymlink(unixfs_block.NewFSPath([]string{"tool"}, false))
		_, err = unixfs_block.Symlink(tree, []string{"bin", "link"}, link, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create the UnixFS object and commit.
	obj, err := tx.CreateObject(ctx, fillTreeKey, ref)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// randomBytes returns n random bytes.
func randomBytes(t *testing.T, n int) []byte {
	data := make([]byte, n)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

// rootRef returns the root block of the mounted UnixFS object.
func (f *fillFixture) rootRef(t *testing.T) *block.BlockRef {
	// Read the object in the mounted head.
	ctx := t.Context()
	objState, found, err := f.mounted.GetObject(ctx, fillTreeKey)
	defer world.ReleaseObjectState(objState)
	if err != nil || !found {
		t.Fatalf("mounted tree: found=%v err=%v", found, err)
	}

	// Return its root reference.
	ref, _, err := objState.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ref.GetRootRef()
}

// open opens the mounted tree reading with ctx.
func (f *fillFixture) open(ctx context.Context) (*unixfs.FSHandle, error) {
	return unixfs.NewFSHandle(unixfs_world.NewFSCursorWithContext(ctx, f.le, f.mounted, fillTreeKey, unixfs_world.FSType_FSType_FS_NODE, nil, false))
}

// treeFill returns the fill of the mounted tree with prefetch. Its Open
// counts the opens and the roots it has not released, and records whether
// every open read with the background class.
func (f *fillFixture) treeFill(t *testing.T, prefetch func(context.Context) error) *TreeFill {
	return &TreeFill{
		Key:      f.key,
		Prefetch: prefetch,
		Open: func(ctx context.Context) (*unixfs.FSHandle, error) {
			// Require the background class on the fill's reads.
			if !block.IsBackground(ctx) {
				t.Error("the fill opened the tree without the background class")
			}
			f.opens.Add(1)

			// Open the tree and count it until the fill releases it.
			h, err := f.open(ctx)
			if err != nil {
				return nil, err
			}
			f.openRoots.Add(1)
			h.AddReleaseCallback(func() { f.openRoots.Add(-1) })
			return h, nil
		},
	}
}

// foreground opens a foreground handle on the mounted tree for the test.
func (f *fillFixture) foreground(t *testing.T) *unixfs.FSHandle {
	// Open the tree with the test context.
	t.Helper()
	h, err := f.open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Release)
	return h
}

// jobState returns the first state of the fill job that check accepts.
func (f *fillFixture) jobState(t *testing.T, check func(*background.JobState) bool) *background.JobState {
	// Reference the job until check accepts its state.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	noop := func(context.Context) error { return nil }
	state, _, ref, err := bus.ExecWaitValue(ctx, f.b, background.NewRunJob(TreeFillKey(f.key), noop), nil, nil, func(s *background.JobState) (bool, error) {
		return check(s), nil
	})
	if err != nil {
		t.Fatalf("fill job: %v", err)
	}
	ref.Release()
	return state
}

// jobCount counts the job instances registered under the fill key.
func (f *fillFixture) jobCount() int {
	var n int
	for _, inst := range f.b.GetDirectives() {
		if d, ok := inst.GetDirective().(background.RunJob); ok && d.RunJobKey() == TreeFillKey(f.key) {
			n++
		}
	}
	return n
}

// waitFor polls cond until it holds or 30 seconds pass.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// backgroundControllerRefs counts the references keeping the background
// controller loaded on the bus.
func (f *fillFixture) backgroundControllerRefs() int {
	var n int
	for _, inst := range f.b.GetDirectives() {
		if d, ok := inst.GetDirective().(resolver.LoadControllerWithConfig); ok {
			if _, ok := d.GetLoadControllerConfig().(*background.Config); ok {
				n++
			}
		}
	}
	return n
}

// fillGoroutines counts the goroutines running a fill or holding one.
func fillGoroutines() int {
	// Dump every goroutine's stack.
	buf := make([]byte, 4<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])

	// Count the stacks in the fill.
	var n int
	for g := range strings.SplitSeq(stacks, "\n\n") {
		if strings.Contains(g, "unixfs/fuse.runTreeFill") || strings.Contains(g, "unixfs/fuse.holdTreeFill") {
			n++
		}
	}
	return n
}

// waitReleased waits until the fill of the fixture holds no job, mount
// registration, opened tree or goroutine.
func (f *fillFixture) waitReleased(t *testing.T) {
	t.Helper()
	waitFor(t, "the fill to release", func() bool {
		return f.jobCount() == 0 && f.backgroundControllerRefs() == 0 && treeFillMounts.count(f.b, f.key) == 0 && f.openRoots.Load() == 0 && fillGoroutines() == 0
	})
}

// readWholeTree lists every directory of the published tree and reads every
// file and the link through h, requiring the published contents.
func (f *fillFixture) readWholeTree(t *testing.T, h *unixfs.FSHandle) {
	// Read and compare each file.
	t.Helper()
	ctx := t.Context()
	dirs := map[string]bool{".": true}
	for name, file := range f.files {
		fh, _, err := h.LookupPath(ctx, name)
		if err != nil {
			t.Fatalf("lookup %s: %v", name, err)
		}
		got, err := unixfs.ReadFile(ctx, fh)
		fh.Release()
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !bytes.Equal(got, file.Data) {
			t.Fatalf("%s differs from the published file", name)
		}
		for d := path.Dir(name); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}

	// List each directory with the metadata of its entries.
	for dir := range dirs {
		dh, _, err := h.LookupPath(ctx, dir)
		if err != nil {
			t.Fatalf("lookup %s: %v", dir, err)
		}
		err = dh.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
			child, err := dh.Lookup(ctx, ent.GetName())
			if err != nil {
				return err
			}
			defer child.Release()
			_, err = child.GetFileInfo(ctx)
			return err
		})
		dh.Release()
		if err != nil {
			t.Fatalf("list %s: %v", dir, err)
		}
	}

	// Read the link.
	link, _, err := h.LookupPath(ctx, "bin/link")
	if err != nil {
		t.Fatal(err)
	}
	defer link.Release()
	target, _, err := link.Readlink(ctx, "")
	if err != nil {
		t.Fatalf("read bin/link: %v", err)
	}
	if len(target) != 1 || target[0] != "tool" {
		t.Fatalf("bin/link points at %v", target)
	}
}

// readFile reads the file at p under root with ctx.
func readFile(ctx context.Context, root *unixfs.FSHandle, p string) error {
	// Open the file.
	h, _, err := root.LookupPath(ctx, p)
	if err != nil {
		return err
	}
	defer h.Release()

	// Read it whole.
	_, err = unixfs.ReadFile(ctx, h)
	return err
}

// statsLine formats the pack reader stats of the mount.
func statsLine(s packfile_store.PackfileStoreStats) string {
	return fmt.Sprintf("fetches=%d ranges=%d index-tails=%d fetched-bytes=%d", s.FetchCount, s.RangeRequestCount, s.IndexTailFetchCount, s.FetchedBytes)
}

// sameFetches reports whether two stats snapshots made the same CDN fetches.
func sameFetches(a, b packfile_store.PackfileStoreStats) bool {
	return a.FetchCount == b.FetchCount && a.RangeRequestCount == b.RangeRequestCount && a.IndexTailFetchCount == b.IndexTailFetchCount && a.FetchedBytes == b.FetchedBytes
}

// fillTransport counts the pack requests of a CDN mount by read class and can
// stall its background requests.
type fillTransport struct {
	// base carries the requests.
	base http.RoundTripper
	// foreground counts interactive pack requests.
	foreground atomic.Int64
	// background counts background pack requests.
	background atomic.Int64
	// stalled counts the background requests held now.
	stalled atomic.Int64
	// raised counts held requests released because a foreground read raised
	// them.
	raised atomic.Int64
	// mtx guards gate.
	mtx sync.Mutex
	// gate holds background requests until closed. Nil holds none.
	gate chan struct{}
}

// RoundTrip counts a pack request and holds it while background requests
// are stalled and it serves no foreground read.
func (tr *fillTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Count the pack request by class and hold a background one.
	if strings.HasSuffix(req.URL.Path, ".kvf") {
		if block.ReadClassOf(req.Context()) == block.ReadInteractive {
			tr.foreground.Add(1)
		} else {
			tr.background.Add(1)
			tr.hold(req.Context())
		}
	}

	// Send the request.
	return tr.base.RoundTrip(req)
}

// hold waits while the gate is shut, until a foreground read raises the
// request or the request ends.
func (tr *fillTransport) hold(ctx context.Context) {
	// Read the gate.
	tr.mtx.Lock()
	gate := tr.gate
	tr.mtx.Unlock()
	if gate == nil {
		return
	}

	// Wait for the gate, a raise or the end of the request.
	tr.stalled.Add(1)
	defer tr.stalled.Add(-1)
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-gate:
			return
		case <-ctx.Done():
			return
		case <-tick.C:
			if block.ReadClassOf(ctx) == block.ReadInteractive {
				tr.raised.Add(1)
				return
			}
		}
	}
}

// shut stalls background requests until open.
func (tr *fillTransport) shut() {
	tr.mtx.Lock()
	tr.gate = make(chan struct{})
	tr.mtx.Unlock()
}

// open releases the stalled background requests.
func (tr *fillTransport) open() {
	tr.mtx.Lock()
	if tr.gate != nil {
		close(tr.gate)
		tr.gate = nil
	}
	tr.mtx.Unlock()
}

// TestTreeFillRunsAfterPrefetchAndFillsWholeTree starts a fill whose
// prefetch list blocks, checks that the start returns at once and that the
// fill waits for the list, then checks that once the fill is done reading the
// whole tree makes no CDN fetch, and that stopping it releases everything.
func TestTreeFillRunsAfterPrefetchAndFillsWholeTree(t *testing.T) {
	// Build a prefetch list that reads bin/tool in the foreground once the
	// test lets it, noting whether the fill started during it.
	f := newFillFixture(t)
	fg := f.foreground(t)
	letPrefetch := make(chan struct{})
	var prefetched, fillBeforePrefetch atomic.Bool
	prefetch := func(ctx context.Context) error {
		// Wait for the test, then read the listed file in the foreground.
		<-letPrefetch
		if block.IsBackground(ctx) {
			t.Error("the prefetch list ran with the background class")
		}
		err := readFile(ctx, fg, "bin/tool")

		// Record whether the fill had registered or read by the list's end.
		fillBeforePrefetch.Store(f.opens.Load() != 0 || f.jobCount() != 0)
		prefetched.Store(true)
		return err
	}

	// Start the fill, which must return at once.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Now()
	done := StartTreeFill(ctx, f.le, f.b, f.treeFill(t, prefetch))
	startDur := time.Since(start)
	if done == nil {
		t.Fatal("the fill did not start")
	}
	if startDur > 100*time.Millisecond {
		t.Fatalf("starting the fill took %s", startDur)
	}

	// While the prefetch list runs, the fill neither registers nor reads.
	time.Sleep(100 * time.Millisecond)
	if n := f.jobCount(); n != 0 {
		t.Fatalf("%d fill jobs registered before the prefetch list returned", n)
	}
	if f.opens.Load() != 0 || f.transport.background.Load() != 0 {
		t.Fatalf("the fill read before the prefetch list returned: %d opens, %d background requests", f.opens.Load(), f.transport.background.Load())
	}

	// Once the list returns, the fill registers and runs to done with
	// background reads. The test references the job only once it exists, so
	// the fill's own function runs it.
	close(letPrefetch)
	waitFor(t, "the fill job to register", func() bool { return prefetched.Load() && f.jobCount() != 0 })
	f.jobState(t, func(s *background.JobState) bool { return s.GetDone() != nil })
	if !prefetched.Load() || fillBeforePrefetch.Load() {
		t.Fatalf("prefetched=%v, fill seen during the prefetch=%v", prefetched.Load(), fillBeforePrefetch.Load())
	}
	if f.transport.background.Load() == 0 {
		t.Fatal("the fill made no background pack request")
	}
	filled := f.mounted.Store.SnapshotStats()
	filledFg, filledBg := f.transport.foreground.Load(), f.transport.background.Load()
	t.Logf("start returned in %s; after the fill: %s; pack requests: %d foreground, %d background", startDur, statsLine(filled), filledFg, filledBg)

	// Reading the whole tree in the foreground fetches nothing more.
	f.readWholeTree(t, f.foreground(t))
	after := f.mounted.Store.SnapshotStats()
	t.Logf("after reading the whole tree: %s; pack requests: %d foreground, %d background", statsLine(after), f.transport.foreground.Load(), f.transport.background.Load())
	if !sameFetches(filled, after) || f.transport.foreground.Load() != filledFg || f.transport.background.Load() != filledBg {
		t.Fatalf("reading the filled tree fetched from the CDN: %s -> %s", statsLine(filled), statsLine(after))
	}

	// Stopping the mount releases the job, its registration and goroutines.
	cancel()
	<-done
	f.waitReleased(t)
}

// TestTreeFillWithoutPrefetchStartsAtOnce starts a fill with no prefetch
// list and checks that it registers and fills right after the mount.
func TestTreeFillWithoutPrefetchStartsAtOnce(t *testing.T) {
	// Start the fill with no prefetch list.
	f := newFillFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := StartTreeFill(ctx, f.le, f.b, f.treeFill(t, nil))

	// The job registers and finishes.
	waitFor(t, "the fill job to register", func() bool { return f.jobCount() != 0 })
	f.jobState(t, func(s *background.JobState) bool { return s.GetDone() != nil })
	if f.opens.Load() == 0 {
		t.Fatal("the fill never opened the tree")
	}

	// Stopping releases it.
	cancel()
	<-done
	f.waitReleased(t)
}

// TestTreeFillYieldsToForeground stalls every background CDN request and
// checks that foreground reads complete meanwhile. A foreground read releases a
// stalled request whose range it needs, and may fetch the rest of the small tree
// with it, so the fill may finish early, but only once the whole tree is cached.
func TestTreeFillYieldsToForeground(t *testing.T) {
	// Start the fill while no background request can complete.
	f := newFillFixture(t)
	f.transport.shut()
	defer f.transport.open()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := StartTreeFill(ctx, f.le, f.b, f.treeFill(t, nil))
	waitFor(t, "a stalled background request", func() bool { return f.transport.stalled.Load() != 0 })

	// Foreground reads of the largest files complete while the fill stays
	// stalled.
	fg := f.foreground(t)
	begin := time.Now()
	for _, name := range []string{"lib/libbig.so", "bin/tool", "etc/config/app.cfg"} {
		h, _, err := fg.LookupPath(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := unixfs.ReadFile(t.Context(), h)
		h.Release()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, f.files[name].Data) {
			t.Fatalf("%s differs from the published file", name)
		}
	}
	elapsed := time.Since(begin)
	t.Logf("foreground reads took %s with %d background requests stalled, %d raised, %d foreground requests", elapsed, f.transport.stalled.Load(), f.transport.raised.Load(), f.transport.foreground.Load())
	if elapsed > 10*time.Second {
		t.Fatalf("foreground reads waited %s behind the stalled fill", elapsed)
	}
	if state := f.jobState(t, func(*background.JobState) bool { return true }); state.GetDone() != nil {
		filled := f.mounted.Store.SnapshotStats()
		f.readWholeTree(t, fg)
		if after := f.mounted.Store.SnapshotStats(); !sameFetches(filled, after) {
			t.Fatalf("the fill finished before the tree was cached: %s -> %s", statsLine(filled), statsLine(after))
		}
	}

	// Releasing the stall lets the fill finish, and stopping releases it.
	f.transport.open()
	f.jobState(t, func(s *background.JobState) bool { return s.GetDone() != nil })
	cancel()
	<-done
	f.waitReleased(t)
}

// TestTreeFillSharedAndCanceledOnUnmount starts two mounts of one tree while
// the fill is stalled and checks that they share one job, that the job
// outlives the first unmount, and that the last unmount cancels the fill in
// flight and releases it.
func TestTreeFillSharedAndCanceledOnUnmount(t *testing.T) {
	// Start two mounts' fills while background requests are stalled.
	f := newFillFixture(t)
	f.transport.shut()
	defer f.transport.open()
	ctxA, cancelA := context.WithCancel(t.Context())
	defer cancelA()
	ctxB, cancelB := context.WithCancel(t.Context())
	defer cancelB()
	doneA := StartTreeFill(ctxA, f.le, f.b, f.treeFill(t, nil))
	doneB := StartTreeFill(ctxB, f.le, f.b, f.treeFill(t, nil))
	waitFor(t, "both mounts to register", func() bool { return treeFillMounts.count(f.b, f.key) == 2 })
	waitFor(t, "a stalled background request", func() bool { return f.transport.stalled.Load() != 0 })

	// They share one job, which one attempt runs, on the background
	// controller the core bus loaded for it.
	if n := f.backgroundControllerRefs(); n == 0 {
		t.Fatal("the fill holds no background controller reference")
	}
	if n := f.jobCount(); n != 1 {
		t.Fatalf("%d fill jobs registered, want one shared job", n)
	}
	if n := f.opens.Load(); n != 1 {
		t.Fatalf("the fill opened the tree %d times, want once", n)
	}

	// Unmounting the first keeps the fill running for the second.
	cancelA()
	<-doneA
	if n := f.jobCount(); n != 1 {
		t.Fatalf("%d fill jobs after the first unmount, want 1", n)
	}
	if f.openRoots.Load() != 1 || fillGoroutines() == 0 {
		t.Fatalf("the fill stopped at the first unmount: %d open trees, %d goroutines", f.openRoots.Load(), fillGoroutines())
	}

	// Unmounting the second cancels the stalled fill and releases it.
	cancelB()
	select {
	case <-doneB:
	case <-time.After(10 * time.Second):
		t.Fatal("the last unmount did not release the fill")
	}
	f.waitReleased(t)
}
