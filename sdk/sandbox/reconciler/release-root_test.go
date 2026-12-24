//go:build !tinygo

package s4wave_sandbox_reconciler

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/os/boot"
	os_image "github.com/s4wave/spacewave/os/image"
	os_release "github.com/s4wave/spacewave/os/release"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
)

// releaseFixture runs a Reconciler over an in-memory World that holds signed
// releases, with a fake backend that records what it starts.
type releaseFixture struct {
	// tb is the World.
	tb *world_testbed.Testbed
	// rt records each start.
	rt *fakeSandboxRuntime
	// reconciler is under test.
	reconciler *Reconciler
	// key signs the releases of signer.
	key crypto.PrivKey
	// signer is the peer the Device approves unless a test changes it.
	signer peer.ID
}

// newReleaseFixture starts the World and approves one signer.
func newReleaseFixture(t *testing.T) *releaseFixture {
	// Start the World.
	t.Helper()
	le := logrus.NewEntry(logrus.StandardLogger())
	btb, err := hydra_testbed.NewTestbed(t.Context(), le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(btb.Release)
	tb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Run a reconciler that approves the fixture's signer.
	f := &releaseFixture{tb: tb, rt: &fakeSandboxRuntime{}}
	f.key, f.signer = newTestKey(t)
	reg, err := forge_sandbox.NewRegistry(t.Context(), f.rt)
	if err != nil {
		t.Fatal(err)
	}
	f.reconciler = New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/thumper", reg, nil)
	f.reconciler.Mounts().SetImageSigners([]peer.ID{f.signer})
	t.Cleanup(func() { f.reconciler.Close(context.Background()) })
	return f
}

// writeImage stores an image whose workload file holds content, encrypted with
// a transform of its own, and returns its reference.
func (f *releaseFixture) writeImage(t *testing.T, content string) *bucket.ObjectRef {
	// Write under a fresh transform. The stage keeps the blocks, as the output of
	// the build Task does in a Space.
	t.Helper()
	transform, err := os_image.NewTransform()
	if err != nil {
		t.Fatal(err)
	}
	cs, stage, err := world.OpenStagedCursor(t.Context(), f.tb.WorldState, &bucket.ObjectRef{TransformConf: transform})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stage.Release)

	// Write the tree the image build Step writes.
	image, err := boot.WriteImage(t.Context(), cs, strings.NewReader(content), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

// publish writes the release key, whose authorization is signed.
func (f *releaseFixture) publish(t *testing.T, key string, signed *peer.SignedMsg) {
	t.Helper()
	if err := os_release.WriteRelease(t.Context(), f.tb.WorldState, key, &os_release.Release{Authorization: signed}); err != nil {
		t.Fatal(err)
	}
}

// sign authorizes image with key.
func sign(t *testing.T, key crypto.PrivKey, image *bucket.ObjectRef) *peer.SignedMsg {
	t.Helper()
	signed, err := os_image.SignImage(key, image)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// boot requests a sandbox rooted at release and runs one pass.
func (f *releaseFixture) boot(t *testing.T, key, release string) {
	// Create the sandbox and ask for it to run.
	t.Helper()
	now := time.Now().UTC()
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_OsRelease{
			OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: release},
		}},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
	}
	f.apply(t, s4wave_sandbox.NewCreateSandboxOp(key, key, spec, "", now))
	f.apply(t, s4wave_sandbox.NewSetSandboxStateOp(
		key, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, now,
	))
	f.pass(t)
}

// apply commits op.
func (f *releaseFixture) apply(t *testing.T, op world.Operation) {
	t.Helper()
	if _, _, err := f.tb.WorldState.ApplyWorldOp(t.Context(), op, ""); err != nil {
		t.Fatalf("%s: %v", op.TypeID(), err)
	}
}

// pass runs one reconciler pass.
func (f *releaseFixture) pass(t *testing.T) {
	t.Helper()
	if _, err := f.reconciler.ReconcilePass(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// started returns how many sandboxes started and the last root handed over.
func (f *releaseFixture) started() (int, unixfs.FSCursor) {
	f.rt.mtx.Lock()
	defer f.rt.mtx.Unlock()
	if f.rt.lastStart == nil {
		return 0, nil
	}
	return f.rt.starts, f.rt.lastStart.RootCursor
}

// readSandbox returns the sandbox object key.
func (f *releaseFixture) readSandbox(t *testing.T, key string) *s4wave_sandbox.Sandbox {
	// Find the object.
	t.Helper()
	obj, found, err := f.tb.WorldState.GetObject(t.Context(), key)
	if err != nil || !found {
		t.Fatalf("read %s: found=%v err=%v", key, found, err)
	}
	defer world.ReleaseObjectState(obj)

	// Decode its state.
	var sb *s4wave_sandbox.Sandbox
	_, _, err = world.AccessObjectState(t.Context(), obj, false, func(bcs *block.Cursor) error {
		var err error
		sb, err = block.UnmarshalBlock[s4wave_sandbox.Sandbox](t.Context(), bcs)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb
}

// openRoot opens a handle on root, which stays open until root closes.
func openRoot(t *testing.T, root unixfs.FSCursor) *unixfs.FSHandle {
	t.Helper()
	handle, err := unixfs.NewFSHandle(root)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

// readWorkload reads the workload file of the image that root serves.
func readWorkload(t *testing.T, root *unixfs.FSHandle) string {
	// Open the file.
	t.Helper()
	file, err := root.Lookup(t.Context(), "workload")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Release()

	// Read it whole.
	var buf bytes.Buffer
	for {
		chunk := make([]byte, 64)
		n, err := file.ReadAt(t.Context(), int64(buf.Len()), chunk)
		buf.Write(chunk[:n])
		if err == io.EOF || (err == nil && n == 0) {
			return buf.String()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestReleaseRoot checks that a sandbox runs the image its release authorizes,
// that a running sandbox keeps its image when the release moves on, that the next
// sandbox gets the new image, and that a stop closes the root.
func TestReleaseRoot(t *testing.T) {
	// Boot a sandbox on the first image.
	f := newReleaseFixture(t)
	f.publish(t, "os/release/dev", sign(t, f.key, f.writeImage(t, "image one")))
	f.boot(t, "sandbox/1", "os/release/dev")
	starts, first := f.started()
	if starts != 1 || first == nil {
		t.Fatalf("starts=%d root=%v: %s", starts, first, f.readSandbox(t, "sandbox/1").GetErrorMessage())
	}
	firstRoot := openRoot(t, first)
	if got := readWorkload(t, firstRoot); got != "image one" {
		t.Fatalf("root holds %q", got)
	}

	// Move the release and boot another.
	f.publish(t, "os/release/dev", sign(t, f.key, f.writeImage(t, "image two")))
	f.boot(t, "sandbox/2", "os/release/dev")
	starts, second := f.started()
	if starts != 2 {
		t.Fatalf("starts=%d after the release moved", starts)
	}
	if got := readWorkload(t, openRoot(t, second)); got != "image two" {
		t.Fatalf("new sandbox runs %q", got)
	}
	if got := readWorkload(t, firstRoot); got != "image one" {
		t.Fatalf("running sandbox moved to %q", got)
	}

	// Stop the first and require its root closed and the second's open.
	f.apply(t, s4wave_sandbox.NewSetSandboxStateOp(
		"sandbox/1", s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT, "", false, time.Now().UTC(),
	))
	f.pass(t)
	if !first.CheckReleased() || second.CheckReleased() {
		t.Fatalf("after stop: stopped root released=%v, running root released=%v", first.CheckReleased(), second.CheckReleased())
	}
}

// TestReleaseRootNeedsApprovedSigner checks that a Device leaves a sandbox
// unclaimed while its policy approves no signer, or only another, and starts it
// once the policy approves the release's signer.
func TestReleaseRootNeedsApprovedSigner(t *testing.T) {
	// Refuse a valid release under policies that do not name its signer.
	f := newReleaseFixture(t)
	f.publish(t, "os/release/dev", sign(t, f.key, f.writeImage(t, "image")))
	_, other := newTestKey(t)
	f.reconciler.Mounts().SetImageSigners(nil)
	f.boot(t, "sandbox/1", "os/release/dev")
	f.reconciler.Mounts().SetImageSigners([]peer.ID{other})
	f.reconciler.NotifyDeclarationChanged()
	f.pass(t)
	f.pass(t)

	// Require no start and no claim, so that another Worker can run it.
	starts, _ := f.started()
	sb := f.readSandbox(t, "sandbox/1")
	if starts != 0 || sb.GetDeviceKey() != "" || sb.GetBackendId() != "" || sb.GetErrorMessage() != "" {
		t.Fatalf("refused sandbox: starts=%d state=%s", starts, sb.String())
	}

	// Approve the signer, as a policy change does, and require a start.
	f.reconciler.Mounts().SetImageSigners([]peer.ID{other, f.signer})
	f.reconciler.NotifyDeclarationChanged()
	f.pass(t)
	if starts, _ := f.started(); starts != 1 {
		t.Fatalf("starts=%d after approval", starts)
	}
}

// TestReleaseRootFailsClosed checks that every release that is not a complete
// image signed for this purpose fails the sandbox without starting it.
func TestReleaseRootFailsClosed(t *testing.T) {
	// Build one good authorization to break in each way.
	f := newReleaseFixture(t)
	image := f.writeImage(t, "image")
	other := f.writeImage(t, "other")
	tampered := sign(t, f.key, image)
	data, err := other.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	tampered.Data = data
	forged := sign(t, f.key, image)
	forgerKey, _ := newTestKey(t)
	forged.Signature = sign(t, forgerKey, image).GetSignature()
	data, err = image.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	wrongPurpose, err := peer.NewSignedMsg("spacewave/test another purpose", f.key, hash.RecommendedHashType, data)
	if err != nil {
		t.Fatal(err)
	}

	// Name a root block the World does not hold.
	absent := image.Clone()
	absent.RootRef, err = block.BuildBlockRef([]byte("absent"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Publish each and give two sandboxes a root that is no release.
	empty, _, err := world.CreateWorldObject(t.Context(), f.tb.WorldState, "os/release/empty", func(bcs *block.Cursor) error {
		bcs.SetBlock(&os_release.Release{}, true)
		return nil
	})
	world.ReleaseObjectState(empty)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(t.Context(), f.tb.WorldState, "os/release/empty", os_release.ReleaseTypeID); err != nil {
		t.Fatal(err)
	}
	f.publish(t, "os/release/tampered", tampered)
	f.publish(t, "os/release/forged", forged)
	f.publish(t, "os/release/purpose", wrongPurpose)
	f.publish(t, "os/release/absent", sign(t, f.key, absent))
	if _, _, err := unixfs_world.FsInit(
		t.Context(), f.tb.WorldState, "", "os/release/untyped", unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now().UTC(),
	); err != nil {
		t.Fatal(err)
	}

	// Require each to fail with a reason.
	for _, name := range []string{"empty", "tampered", "forged", "purpose", "absent", "untyped", "missing"} {
		t.Run(name, func(t *testing.T) {
			key := "sandbox/" + name
			f.boot(t, key, "os/release/"+name)
			sb := f.readSandbox(t, key)
			if sb.GetObservedState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED || sb.GetErrorMessage() == "" {
				t.Fatalf("observed %s: %q", sb.GetObservedState(), sb.GetErrorMessage())
			}
			t.Log(sb.GetErrorMessage())
			if starts, _ := f.started(); starts != 0 {
				t.Fatal("backend started")
			}
		})
	}
}
