package os_vm

import (
	"crypto/rand"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	db_world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	os_image "github.com/s4wave/spacewave/os/image"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	"github.com/sirupsen/logrus"
)

// TestBindVerifiedTargetsSharedRoot verifies that BindVerifiedTargets refuses
// unpinned signers and binds both a VmV86 and a WasiVm object to the exact same
// verified Spacewave OS system root in a Space World.
func TestBindVerifiedTargetsSharedRoot(t *testing.T) {
	// Set up an in-memory World testbed and a Spacewave OS signer keypair.
	ctx := t.Context()
	wtb, err := db_world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()
	le := logrus.NewEntry(logrus.New())
	ws := world.NewEngineWorldState(wtb.Engine, true)

	signerKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signerID, err := peer.IDFromPrivateKey(signerKey)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := peer.IDFromPrivateKey(otherKey)
	if err != nil {
		t.Fatal(err)
	}

	// Build a signed bucket.ObjectRef representing a rehearsed Spacewave OS root.
	rootObj, rootObjRef, err := world.CreateWorldObject(ctx, ws, "os/rehearsed/source", func(bcs *block.Cursor) error {
		bcs.SetBlock(&s4wave_vm.VmV86{Name: "root-placeholder"}, true)
		return nil
	})
	world.ReleaseObjectState(rootObj)
	if err != nil {
		t.Fatal(err)
	}
	tf, err := os_image.NewTransform()
	if err != nil {
		t.Fatal(err)
	}
	imageRef := &bucket.ObjectRef{
		RootRef:       rootObjRef.GetRootRef(),
		TransformConf: tf,
	}
	signed, err := os_image.SignImage(signerKey, imageRef)
	if err != nil {
		t.Fatal(err)
	}

	// Verify an unpinned signer is refused before creating any VM objects.
	now := time.Unix(1700000000, 0).UTC()
	untrustedSpec := &TargetSpec{
		Authorization:     signed,
		PinnedSigners:     []peer.ID{otherID},
		RootfsObjectKey:   "os/roots/r1",
		V86ObjectKey:      "vm/v86/os-r1",
		V86ImageObjectKey: "vm/image/v86/base",
		WasiVmObjectKey:   "vm/wasivm/os-r1",
	}
	if _, err := BindVerifiedTargets(ctx, le, ws, signerID, untrustedSpec, now); err == nil {
		t.Fatal("expected unpinned signer to be refused")
	}
	if has, err := ws.HasObject(ctx, "os/roots/r1"); err != nil || has {
		t.Fatalf("expected no rootfs created on untrusted sign: has=%v err=%v", has, err)
	}

	// Bind both V86 and WasiVM targets to the same verified Spacewave OS system root.
	trustedSpec := &TargetSpec{
		Authorization:     signed,
		PinnedSigners:     []peer.ID{signerID},
		RootfsObjectKey:   "os/roots/r1",
		V86ObjectKey:      "vm/v86/os-r1",
		V86ImageObjectKey: "vm/image/v86/base",
		WasiVmObjectKey:   "vm/wasivm/os-r1",
		WasiVmConfig:      &s4wave_vm.WasiVmConfig{InitPath: "/bin/sh"},
	}
	verifiedRef, err := BindVerifiedTargets(ctx, le, ws, signerID, trustedSpec, now)
	if err != nil {
		t.Fatal(err)
	}
	if !verifiedRef.GetRootRef().EqualsRef(rootObjRef.GetRootRef()) {
		t.Fatalf("verified root ref mismatch: got %v want %v", verifiedRef.GetRootRef(), rootObjRef.GetRootRef())
	}

	// Confirm both V86 (v86/rootfs-override) and WasiVM (wasivm/rootfs) point to os/roots/r1.
	assertGraphEdge(t, ws, "vm/v86/os-r1", string(s4wave_vm.PredV86RootfsOverride), "os/roots/r1")
	assertGraphEdge(t, ws, "vm/wasivm/os-r1", string(s4wave_vm.PredWasiVmRootfs), "os/roots/r1")

	// Bind another target to the root object that holds the verified root.
	secondSpec := &TargetSpec{
		Authorization:   signed,
		PinnedSigners:   []peer.ID{signerID},
		RootfsObjectKey: "os/roots/r1",
		WasiVmObjectKey: "vm/wasivm/os-r1-second",
	}
	if _, err := BindVerifiedTargets(ctx, le, ws, signerID, secondSpec, now); err != nil {
		t.Fatal(err)
	}

	// Refuse a root object that holds something other than the verified root.
	otherObj, _, err := world.CreateWorldObject(ctx, ws, "os/roots/other", func(bcs *block.Cursor) error {
		bcs.SetBlock(&s4wave_vm.VmV86{Name: "unverified"}, true)
		return nil
	})
	world.ReleaseObjectState(otherObj)
	if err != nil {
		t.Fatal(err)
	}
	secondSpec.RootfsObjectKey = "os/roots/other"
	secondSpec.WasiVmObjectKey = "vm/wasivm/os-other"
	if _, err := BindVerifiedTargets(ctx, le, ws, signerID, secondSpec, now); err == nil {
		t.Fatal("expected an unverified root object to be refused")
	}
	if has, err := ws.HasObject(ctx, "vm/wasivm/os-other"); err != nil || has {
		t.Fatalf("VM created over an unverified root: has=%v err=%v", has, err)
	}
}

// assertGraphEdge verifies that ws contains a quad linking subject and predicate to wantObj.
func assertGraphEdge(t *testing.T, ws world.WorldState, subject, predicate, wantObj string) {
	t.Helper()
	quads, err := ws.LookupGraphQuads(t.Context(), world.NewGraphQuadWithKeys(subject, predicate, wantObj, ""), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(quads) == 0 {
		t.Fatalf("missing graph edge (%s, %s, %s)", subject, predicate, wantObj)
	}
}
