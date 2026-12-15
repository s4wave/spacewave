//go:build !js

package wasivm_plugin

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_core "github.com/s4wave/spacewave/bldr/core"
	cdn_bstore "github.com/s4wave/spacewave/core/cdn/bstore"
	"github.com/s4wave/spacewave/core/cdn/hosting/writer/writertest"
	cdn_mirror "github.com/s4wave/spacewave/core/cdn/mirror"
	cdn_publish "github.com/s4wave/spacewave/core/cdn/publish"
	cdn_sharedobject "github.com/s4wave/spacewave/core/cdn/sharedobject"
	"github.com/s4wave/spacewave/core/release/publisher"
	"github.com/s4wave/spacewave/db/background"
	"github.com/s4wave/spacewave/db/block"
	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	db_world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_process "github.com/s4wave/spacewave/sdk/process"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	"github.com/sirupsen/logrus"
)

// Keys of the fill fixture: the published image and its root filesystem in
// the CDN Space, and the image in the VMs' own Space that reads from it.
const (
	fillCdnRootfsKey = "fs/published-rootfs"
	fillCdnImageKey  = "vm-image/published"
	fillImageKey     = "vm-image/cdn"
)

// fillFixture is a root filesystem published to a CDN Space, an image in a
// testbed Space reading from it, and the plugin bus VMs boot it on.
type fillFixture struct {
	// le is the logger.
	le *logrus.Entry
	// b is the plugin's core bus.
	b bus.Bus
	// ws is the testbed Space holding the VMs.
	ws world.WorldState
	// mounts shares the CDN mount among the fixture's VMs.
	mounts *cdnMounts
	// transport carries every CDN request of the mount.
	transport *fillTransport
	// files is the published root filesystem.
	files fstest.MapFS
}

// newFillFixture publishes a root filesystem with an echo init, a /usr tree,
// common programs and their symbolic links to a CDN Space, and creates an
// image reading it in a new testbed Space.
func newFillFixture(t *testing.T) *fillFixture {
	// Lay out the root filesystem.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	initWasm, err := os.ReadFile("testdata/wasivm-echo.wasm")
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"init":            {Data: initWasm, Mode: 0o755},
		"bin/busybox":     {Data: randomBytes(t, 160<<10), Mode: 0o755},
		"usr/bin/htop":    {Data: randomBytes(t, 192<<10), Mode: 0o755},
		"usr/lib/libc.so": {Data: randomBytes(t, 64<<10), Mode: 0o644},
	}
	for i := range 48 {
		files[fmt.Sprintf("usr/share/pkg%02d/doc%d.txt", i/4, i)] = &fstest.MapFile{Data: randomBytes(t, 2<<10), Mode: 0o644}
	}

	// Write it and the published image to a local World.
	lw, err := publisher.OpenLocalWorld(ctx, le, filepath.Join(t.TempDir(), "rootfs.s4wave"), "wasivm-fill", "wasivm-fill")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lw.Release)
	writePublishedImage(t, lw, files)

	// Mirror the World to a CDN Space.
	rig := writertest.NewRig(t)
	_, err = cdn_mirror.MirrorWorld(ctx, lw.Engine, cdn_mirror.Options{
		Publish: cdn_publish.Options{
			Client:      rig.Client(rig.Owner),
			DstSpaceID:  writertest.Space,
			OwnerKeyPem: rig.OwnerPem,
			CdnBaseURL:  rig.PackBase(),
		},
		Uploads:      4,
		MaxPackBytes: 256 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start the plugin bus and a mount table reading the Space through a
	// counting transport.
	b, _, err := bldr_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	transport := &fillTransport{base: http.DefaultTransport}
	mounts := newCdnMounts(func(ctx context.Context, le *logrus.Entry, b bus.Bus, spaceID string) (*cdn_sharedobject.MountedWorld, error) {
		return cdn_sharedobject.MountWorldWithOptions(ctx, le, b, cdn_bstore.Options{
			CdnBaseURL:         rig.PackBase(),
			RootPointerBaseURL: rig.RootsURL,
			SpaceID:            spaceID,
			HttpClient:         &http.Client{Transport: transport},
		})
	})

	// Create the image reading the published image in a testbed Space.
	wtb, err := db_world_testbed.Default(ctx, db_world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wtb.Release)
	ws := world.NewEngineWorldState(wtb.Engine, true)
	createImage := s4wave_vm.NewCreateWasiVmImageOp(fillImageKey, &s4wave_vm.WasiVmImage{
		Name:      "cdn",
		CdnSource: &s4wave_vm.VmImageCdnSource{SpaceId: writertest.Space, ObjectKey: fillCdnImageKey},
	}, time.Unix(1, 0))
	if _, _, err := ws.ApplyWorldOp(ctx, createImage, ""); err != nil {
		t.Fatal(err)
	}
	return &fillFixture{le: le, b: b, ws: ws, mounts: mounts, transport: transport, files: files}
}

// writePublishedImage writes files as the root filesystem of a published
// image in lw, with /bin/ls a relative link to busybox and /usr/bin/env an
// absolute one.
func writePublishedImage(t *testing.T, lw *publisher.LocalWorld, files fstest.MapFS) {
	// Open a write transaction.
	ctx := t.Context()
	tx, err := lw.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Write the root filesystem with its symbolic links.
	ref, err := world.AccessObject(ctx, tx.AccessWorldState, nil, func(bcs *block.Cursor) error {
		// Copy the files into a new tree.
		if err := unixfs_block.CreateFromFS(ctx, bcs, files, nil); err != nil {
			return err
		}

		// Link the programs io/fs cannot describe.
		tree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if err != nil {
			return err
		}
		lsLink := unixfs_block.NewFSSymlink(unixfs_block.NewFSPath([]string{"busybox"}, false))
		if _, err := unixfs_block.Symlink(tree, []string{"bin", "ls"}, lsLink, nil); err != nil {
			return err
		}
		envLink := unixfs_block.NewFSSymlink(unixfs_block.NewFSPath([]string{"bin", "busybox"}, true))
		_, err = unixfs_block.Symlink(tree, []string{"usr", "bin", "env"}, envLink, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	obj, err := tx.CreateObject(ctx, fillCdnRootfsKey, ref)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}

	// Write the published image and link it to the root filesystem.
	imgRef, err := world.AccessObject(ctx, tx.AccessWorldState, nil, func(bcs *block.Cursor) error {
		bcs.SetBlock(&s4wave_vm.WasiVmImage{Name: "published"}, true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err := tx.CreateObject(ctx, fillCdnImageKey, imgRef)
	world.ReleaseObjectState(img)
	if err != nil {
		t.Fatal(err)
	}
	edge := world.NewGraphQuadWithKeys(fillCdnImageKey, string(s4wave_vm.PredWasiVmImageRootfs), fillCdnRootfsKey, "")
	if err := tx.SetGraphQuad(ctx, edge); err != nil {
		t.Fatal(err)
	}

	// Commit the World.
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

// startVm creates a VM on the fixture image and runs it until it is
// running. The returned function stops it and waits until the VM resource
// has released its run.
func (f *fillFixture) startVm(t *testing.T, vmKey string) func() {
	// Create the VM and start it.
	ctx := t.Context()
	create := s4wave_vm.NewCreateWasiVmOp(vmKey, "test", "", fillImageKey, time.Unix(1, 0))
	create.Config = &s4wave_vm.WasiVmConfig{InitPath: "/init"}
	if _, _, err := f.ws.ApplyWorldOp(ctx, create, ""); err != nil {
		t.Fatal(err)
	}
	start := s4wave_vm.NewSetWasiVmStateOp(vmKey, s4wave_vm.VmState_VmState_RUNNING)
	if _, _, err := f.ws.ApplyWorldOp(ctx, start, ""); err != nil {
		t.Fatal(err)
	}

	// Serve the VM resource the way the plugin does, recording when its
	// execution ends.
	vm := &vmResource{le: f.le, b: f.b, mounts: f.mounts, objectKey: vmKey, ws: f.ws, consoles: newConsoleTable()}
	ended := make(chan struct{})
	mux := srpc.NewMux()
	if err := s4wave_process.SRPCRegisterPersistentExecutionService(mux, &endedExecution{vmResource: vm, ended: ended}); err != nil {
		t.Fatal(err)
	}
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))

	// Run its execution until it is running.
	execCtx, cancel := context.WithCancel(ctx)
	exec, err := s4wave_process.NewSRPCPersistentExecutionServiceClient(client).Execute(execCtx, &s4wave_process.ExecuteRequest{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	waitExecutionState(t, exec, s4wave_process.ExecutionState_ExecutionState_RUNNING)
	return func() {
		// Cancel the execution and wait for the resource to release the run.
		cancel()
		_ = exec.Close()
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Fatalf("the execution of %s did not end", vmKey)
		}
	}
}

// endedExecution closes ended once an execution of its VM returns.
type endedExecution struct {
	*vmResource
	// ended is closed when Execute returns.
	ended chan struct{}
}

// Execute runs the VM's execution and closes ended once it returns.
func (e *endedExecution) Execute(req *s4wave_process.ExecuteRequest, stream s4wave_process.SRPCPersistentExecutionService_ExecuteStream) error {
	defer close(e.ended)
	return e.vmResource.Execute(req, stream)
}

// fillKey returns the job key of the fixture's fill, read from the shared
// mount.
func (f *fillFixture) fillKey(t *testing.T) string {
	// Read the root block the fill is keyed by.
	fill := &rootfsFill{le: f.le, b: f.b, mounts: f.mounts, spaceID: writertest.Space, key: fillCdnRootfsKey}
	ref, err := fill.rootRef(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return rootfsFillKey(writertest.Space, ref)
}

// jobState returns the first state of the job key that check accepts. It
// watches through a RunJob of its own, so it first waits for the fill to
// register the key: equivalent RunJobs share the run of the first one added,
// and a watcher added first would run its no-op in place of the fill.
func (f *fillFixture) jobState(t *testing.T, key string, check func(*background.JobState) bool) *background.JobState {
	// Wait for the fill's own registration of the key: the bus offers the
	// handler every existing directive and each one added after it.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	registered := make(chan struct{})
	var once sync.Once
	removeHandler, err := f.b.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		if d, ok := di.GetDirective().(background.RunJob); ok && d.RunJobKey() == key {
			once.Do(func() { close(registered) })
		}
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-registered:
		removeHandler()
	case <-ctx.Done():
		removeHandler()
		t.Fatalf("the fill registered no job under %s", key)
	}

	// Reference the job until check accepts its state.
	noop := func(context.Context) error { return nil }
	state, _, ref, err := bus.ExecWaitValue(ctx, f.b, background.NewRunJob(key, noop), nil, nil, func(s *background.JobState) (bool, error) {
		return check(s), nil
	})
	if err != nil {
		t.Fatalf("job %s: %v", key, err)
	}
	ref.Release()
	return state
}

// jobCount counts the job instances registered under key.
func (f *fillFixture) jobCount(key string) int {
	var n int
	for _, inst := range f.b.GetDirectives() {
		if d, ok := inst.GetDirective().(background.RunJob); ok && d.RunJobKey() == key {
			n++
		}
	}
	return n
}

// waitReleased waits until no job is registered under key and no CDN mount
// is held.
func (f *fillFixture) waitReleased(t *testing.T, key string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for f.jobCount(key) != 0 || f.mounts.count() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("after stop: %d jobs under the fill key, %d CDN mounts held", f.jobCount(key), f.mounts.count())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// openShared opens a foreground handle on the published root filesystem
// through the shared mount.
func (f *fillFixture) openShared(t *testing.T) (*unixfs.FSHandle, func()) {
	// Hold the shared mount.
	t.Helper()
	ctx := t.Context()
	m, ok := f.mounts.acquireExisting(f.b, writertest.Space)
	if !ok {
		t.Fatal("the CDN Space is not mounted")
	}

	// Open the root filesystem in it.
	fsh, err := unixfs.NewFSHandle(unixfs_world.NewFSCursorWithContext(ctx, f.le, m.world, fillCdnRootfsKey, unixfs_world.FSType_FSType_FS_NODE, nil, false))
	if err != nil {
		f.mounts.release(m)
		t.Fatal(err)
	}
	return fsh, func() {
		fsh.Release()
		f.mounts.release(m)
	}
}

// stats returns the pack reader stats of the shared mount.
func (f *fillFixture) stats(t *testing.T) packfile_store.PackfileStoreStats {
	// Snapshot the store while holding the mount.
	t.Helper()
	m, ok := f.mounts.acquireExisting(f.b, writertest.Space)
	if !ok {
		t.Fatal("the CDN Space is not mounted")
	}
	defer f.mounts.release(m)
	return m.world.Store.SnapshotStats()
}

// readProgramFile reads the program at p under root, following links, and
// requires the content of want.
func readProgramFile(t *testing.T, root *unixfs.FSHandle, p string, want []byte) {
	// Resolve the program.
	t.Helper()
	ctx := t.Context()
	h, err := resolveFile(ctx, root, p)
	if err != nil {
		t.Fatalf("resolve %s: %v", p, err)
	}
	if h == nil {
		t.Fatalf("%s is missing", p)
	}
	defer h.Release()

	// Read and compare it.
	got, err := unixfs.ReadFile(ctx, h)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the published file", p)
	}
}

// TestRootfsFillServesListingAndProgramsFromCache boots a VM on a published
// image, waits for its fill, and checks that listing /usr and reading the
// common programs fetch nothing from the CDN.
func TestRootfsFillServesListingAndProgramsFromCache(t *testing.T) {
	// Boot a VM and wait for the fill of its root filesystem.
	f := newFillFixture(t)
	stop := f.startVm(t, "vm/wasivm/a")
	key := f.fillKey(t)
	f.jobState(t, key, func(s *background.JobState) bool { return s.GetDone() != nil })
	filled := f.stats(t)
	t.Logf(
		"after the fill: %d fetches, %d range requests, %d index tail fetches, %d fetched bytes; pack requests: %d foreground, %d background",
		filled.FetchCount, filled.RangeRequestCount, filled.IndexTailFetchCount, filled.FetchedBytes,
		f.transport.foreground.Load(), f.transport.background.Load(),
	)
	if f.transport.background.Load() == 0 {
		t.Fatal("the fill made no background pack request")
	}

	// List /usr recursively with each node's metadata, as ls -lR does.
	fsh, release := f.openShared(t)
	usr, _, err := fsh.LookupPath(t.Context(), "usr")
	if err != nil {
		t.Fatal(err)
	}
	listing := &rootfsFillStats{}
	err = listing.walkDir(t.Context(), usr)
	usr.Release()
	if err != nil {
		t.Fatal(err)
	}
	if listing.entries < 48+12 {
		t.Fatalf("the /usr listing read %d entries", listing.entries)
	}

	// Start the common programs: read them whole, following their links.
	readProgramFile(t, fsh, "/usr/bin/htop", f.files["usr/bin/htop"].Data)
	readProgramFile(t, fsh, "/bin/ls", f.files["bin/busybox"].Data)
	readProgramFile(t, fsh, "/usr/bin/env", f.files["bin/busybox"].Data)
	release()

	// Require that none of it reached the CDN.
	after := f.stats(t)
	t.Logf("after the listing and programs: %d fetches, %d range requests, %d index tail fetches", after.FetchCount, after.RangeRequestCount, after.IndexTailFetchCount)
	if after.FetchCount != filled.FetchCount || after.RangeRequestCount != filled.RangeRequestCount || after.IndexTailFetchCount != filled.IndexTailFetchCount {
		t.Fatalf("reads after the fill fetched from the CDN: fetches %d -> %d, ranges %d -> %d, index tails %d -> %d",
			filled.FetchCount, after.FetchCount, filled.RangeRequestCount, after.RangeRequestCount, filled.IndexTailFetchCount, after.IndexTailFetchCount)
	}

	// Stopping the VM releases the job and the mount.
	stop()
	f.waitReleased(t, key)
}

// TestRootfsFillYieldsToBootAndForeground stalls every background CDN
// request and checks that a VM boots and a foreground read of a program
// completes while the fill cannot progress.
func TestRootfsFillYieldsToBootAndForeground(t *testing.T) {
	// Boot a VM while no background request can complete.
	f := newFillFixture(t)
	f.transport.shut()
	defer f.transport.open()
	stop := f.startVm(t, "vm/wasivm/a")

	// The fill is registered and stalled, not done.
	key := f.fillKey(t)
	state := f.jobState(t, key, func(*background.JobState) bool { return true })
	if state.GetDone() != nil {
		t.Fatal("the fill finished before boot returned with every background request stalled")
	}
	deadline := time.Now().Add(30 * time.Second)
	for f.transport.stalled.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the fill made no background request")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// A foreground read of a program completes while the fill stays stalled.
	fsh, release := f.openShared(t)
	start := time.Now()
	readProgramFile(t, fsh, "/usr/bin/htop", f.files["usr/bin/htop"].Data)
	elapsed := time.Since(start)
	release()
	t.Logf("foreground read took %s with %d background requests stalled, %d raised", elapsed, f.transport.stalled.Load(), f.transport.raised.Load())
	// The fill may finish only through a raise: the raised request goes on,
	// and the rest of what the fill reads may already be local from the
	// foreground read. Without a raise, every request it made is still held.
	if state := f.jobState(t, key, func(*background.JobState) bool { return true }); state.GetDone() != nil && f.transport.raised.Load() == 0 {
		t.Fatal("the fill finished while its requests were stalled")
	}

	// Releasing the stall lets the fill finish, and stopping releases it.
	f.transport.open()
	f.jobState(t, key, func(s *background.JobState) bool { return s.GetDone() != nil })
	stop()
	f.waitReleased(t, key)
}

// TestRootfsFillSharedByVms boots two VMs on one published image and checks
// that they share one mount and one fill, which stays until both stop.
func TestRootfsFillSharedByVms(t *testing.T) {
	// Boot two VMs on the image.
	f := newFillFixture(t)
	stopA := f.startVm(t, "vm/wasivm/a")
	stopB := f.startVm(t, "vm/wasivm/b")

	// They share one fill and one mount.
	key := f.fillKey(t)
	f.jobState(t, key, func(s *background.JobState) bool { return s.GetDone() != nil })
	if n := f.jobCount(key); n != 1 {
		t.Fatalf("%d fill jobs registered, want one shared job", n)
	}
	if n := f.mounts.count(); n != 1 {
		t.Fatalf("%d CDN mounts held, want one shared mount", n)
	}

	// Stopping one VM keeps the fill and the mount for the other.
	stopA()
	if n := f.jobCount(key); n != 1 {
		t.Fatalf("%d fill jobs after one VM stopped, want 1", n)
	}
	if n := f.mounts.count(); n != 1 {
		t.Fatalf("%d CDN mounts after one VM stopped, want 1", n)
	}

	// Stopping the other releases both.
	stopB()
	f.waitReleased(t, key)
}

// TestResolveFileSkipsMissing checks that the program list tolerates paths a
// root filesystem lacks, and paths through a file.
func TestResolveFileSkipsMissing(t *testing.T) {
	// Open a root filesystem holding one file.
	ctx := t.Context()
	wtb, err := db_world_testbed.Default(ctx, db_world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()
	ws := world.NewEngineWorldState(wtb.Engine, true)
	writeRootfsFile(t, ws, "fs/rootfs", "init", []byte("init"))
	fsh, err := unixfs.NewFSHandle(unixfs_world.NewFSCursorWithContext(ctx, wtb.Logger, ws, "fs/rootfs", unixfs_world.FSType_FSType_FS_NODE, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	defer fsh.Release()

	// Missing programs, paths through a file and directories resolve to none.
	for _, p := range []string{"/usr/bin/htop", "/init/sh", "/"} {
		h, err := resolveFile(ctx, fsh, p)
		if err != nil || h != nil {
			t.Fatalf("resolve %s = %v, %v; want nothing", p, h, err)
		}
	}

	// The fill's program pass reads only the file that exists.
	stats := &rootfsFillStats{}
	for _, p := range append(rootfsFillPrograms, "/init") {
		if err := stats.readProgram(ctx, fsh, p); err != nil {
			t.Fatal(err)
		}
	}
	if stats.programs != 1 || stats.bytes != 4 {
		t.Fatalf("read %d programs of %d bytes, want 1 of 4", stats.programs, stats.bytes)
	}
}
