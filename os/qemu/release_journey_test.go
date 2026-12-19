package os_qemu_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	"github.com/s4wave/spacewave/os/boot"
	os_image "github.com/s4wave/spacewave/os/image"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release "github.com/s4wave/spacewave/os/release"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
	os_system "github.com/s4wave/spacewave/os/system"
	os_system_controller "github.com/s4wave/spacewave/os/system/controller"
	os_system_stager "github.com/s4wave/spacewave/os/system/stager"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

// journeyExecHandle implements forge_target.ExecControllerHandle over a testbed
// World engine while capturing SetOutputs for in-memory Flowgraph Step checks.
type journeyExecHandle struct {
	// uniqueID identifies this synthetic execution pass.
	uniqueID string
	// peerID is the peer signing or publishing this step.
	peerID peer.ID
	// storage is the Forge stage holding staged and committed blocks.
	storage world.WorldStorage
	// ts is the step timestamp.
	ts *timestamp.Timestamp
	// outputs captures values emitted by SetOutputs.
	outputs forge_value.ValueSlice
}

// GetExecutionUniqueId returns the synthetic execution ID.
func (h *journeyExecHandle) GetExecutionUniqueId() string { return h.uniqueID }

// GetExecutionObjectKey returns the synthetic execution object key.
func (h *journeyExecHandle) GetExecutionObjectKey() string { return h.uniqueID }

// GetExecutionClaimEpoch returns zero for in-memory tests.
func (h *journeyExecHandle) GetExecutionClaimEpoch() uint64 { return 0 }

// GetPeerId returns the signing peer ID.
func (h *journeyExecHandle) GetPeerId() peer.ID { return h.peerID }

// GetTimestamp returns the step timestamp.
func (h *journeyExecHandle) GetTimestamp() *timestamp.Timestamp { return h.ts }

// AccessStorage runs cb against a bucket lookup cursor rooted at ref in storage.
func (h *journeyExecHandle) AccessStorage(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	return h.storage.AccessWorldState(ctx, ref, cb)
}

// SetOutputs records the emitted outputs for the test caller.
func (h *journeyExecHandle) SetOutputs(_ context.Context, vals forge_value.ValueSlice, _ bool) error {
	h.outputs = vals
	return nil
}

// WriteLog discards step logs in unit tests.
func (h *journeyExecHandle) WriteLog(context.Context, string, string) error { return nil }

// SetWaiting records nothing in unit tests.
func (h *journeyExecHandle) SetWaiting(context.Context, *forge_target.Waiting) error { return nil }

// _ verifies journeyExecHandle implements ExecControllerHandle.
var _ forge_target.ExecControllerHandle = (*journeyExecHandle)(nil)

// buildTarArchive creates an in-memory tar archive from relative file paths.
func buildTarArchive(t *testing.T, files map[string]string) *bytes.Reader {
	// Write each file entry into a deterministic tar buffer.
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

// writeOSImage stores a UnixFS OS image in the Space and anchors it as an object.
func writeOSImage(
	t *testing.T,
	ctx context.Context,
	eng world.Engine,
	objectKey string,
	initBytes, busyboxBytes []byte,
	files map[string]string,
) *bucket.ObjectRef {
	// Build the UnixFS OS image under a fresh transform and anchor its root.
	t.Helper()
	var archive io.Reader
	if len(files) > 0 {
		archive = buildTarArchive(t, files)
	}
	var ref *bucket.ObjectRef
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		cs, err := ws.BuildStorageCursor(ctx)
		if err != nil {
			return err
		}
		defer cs.Release()
		tr, err := os_image.NewTransform()
		if err != nil {
			return err
		}
		trCursor, err := cs.FollowRef(ctx, &bucket.ObjectRef{TransformConf: tr})
		if err != nil {
			return err
		}
		defer trCursor.Release()

		// Write the image tree and anchor it as a Space object.
		ref, err = boot.WriteImage(ctx, trCursor, bytes.NewReader(initBytes), bytes.NewReader(busyboxBytes), archive)
		if err != nil {
			return err
		}
		obj, err := ws.CreateObject(ctx, objectKey, ref)
		world.ReleaseObjectState(obj)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// exportImageTree exports image from eng into an s4db image store directory
// and uploads that directory as a Forge UnixFS input value.
func exportImageTree(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	eng world.Engine,
	handle *journeyExecHandle,
	image *bucket.ObjectRef,
) *forge_value.Value {
	// Export the image blocks into a fresh image.s4wave store directory.
	t.Helper()
	dir := filepath.Join(t.TempDir(), "image")
	cs, err := eng.BuildStorageCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = boot.ExportImage(ctx, le, dir, cs.GetBlockStore(), image)
	cs.Release()
	if err != nil {
		t.Fatal(err)
	}

	// Store the exported image directory as a UnixFS tree for os/image/sign.
	ref, err := forge_lib_util_inputfs.StoreDir(ctx, handle, dir)
	if err != nil {
		t.Fatal(err)
	}
	return forge_value.NewValueWithBlockRef(os_image_sign.InputImage, ref)
}

// storeReceiptTree writes a rehearsal receipt directory holding root and
// returns it as a Forge UnixFS input value.
func storeReceiptTree(
	t *testing.T,
	ctx context.Context,
	handle *journeyExecHandle,
	root *block.BlockRef,
) *forge_value.Value {
	// Write the receipt root file and upload the directory to Space storage.
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "root"), []byte(root.MarshalString()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref, err := forge_lib_util_inputfs.StoreDir(ctx, handle, dir)
	if err != nil {
		t.Fatal(err)
	}
	return forge_value.NewValueWithBlockRef(os_image_sign.InputRehearsed, ref)
}

// runSignAndPublish executes os/image/sign (with optional receipt) and then
// os/release/publish, returning the published os/release object payload.
func runSignAndPublish(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	tb *world_testbed.Testbed,
	storage world.WorldStorage,
	signerID peer.ID,
	imageVal, receiptVal *forge_value.Value,
) (*os_release.Release, error) {
	// Run os/image/sign with image and optional rehearsed receipt.
	t.Helper()
	signHandle := &journeyExecHandle{
		uniqueID: "sign-" + time.Now().Format("150405.000000000"),
		peerID:   signerID,
		storage:  storage,
		ts:       timestamp.Now(),
	}
	signInputs := forge_target.InputMap{os_image_sign.InputImage: forge_target.NewInputValueInline(imageVal)}
	if receiptVal != nil {
		signInputs[os_image_sign.InputRehearsed] = forge_target.NewInputValueInline(receiptVal)
	}
	signCtrl := os_image_sign.NewController(le, tb.Bus, &os_image_sign.Config{})
	if err := signCtrl.InitForgeExecController(ctx, signInputs, signHandle); err != nil {
		return nil, err
	}
	if err := signCtrl.Execute(ctx); err != nil {
		return nil, err
	}
	if len(signHandle.outputs) != 1 {
		t.Fatalf("os/image/sign emitted %d outputs, want 1", len(signHandle.outputs))
	}

	// Feed the signed authorization output into os/release/publish.
	pubHandle := &journeyExecHandle{
		uniqueID: "publish-" + time.Now().Format("150405.000000000"),
		peerID:   signerID,
		storage:  storage,
		ts:       timestamp.Now(),
	}
	pubCtrl := os_release_publish.NewController(&os_release_publish.Config{})
	pubInputs := forge_target.InputMap{os_release_publish.InputAuthorization: forge_target.NewInputValueInline(signHandle.outputs[0])}
	if err := pubCtrl.InitForgeExecController(ctx, pubInputs, pubHandle); err != nil {
		return nil, err
	}
	if err := pubCtrl.Execute(ctx); err != nil {
		return nil, err
	}
	if len(pubHandle.outputs) != 1 {
		t.Fatalf("os/release/publish emitted %d outputs, want 1", len(pubHandle.outputs))
	}

	// Read back the published os/release block from Space storage.
	var rel *os_release.Release
	_, err := forge_target.AccessValue(ctx, pubHandle, pubHandle.outputs[0], func(bcs *block.Cursor) error {
		var uerr error
		rel, uerr = block.UnmarshalBlock[os_release.Release](ctx, bcs)
		return uerr
	})
	return rel, err
}

// TestOSProfileReleaseJourney exercises Check 4 end to end in an in-memory
// Space: optional rehearsal (verified, mismatched, and skipped), signing and
// release publishing, os/system NodeType compilation with reboot_policy=manual,
// approval refusal, edited-option verification inside the served UnixFS root,
// boot-set staging, broken trial failure, and rollback with fixture data intact.
func TestOSProfileReleaseJourney(t *testing.T) {
	// Opt into immutable FAT boot-set selector updates for this full journey test.
	t.Setenv(boot.BootSetSelectorEnv, "1")

	// Start an in-memory Space and register the Space owner's signing peer.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ownerPeer, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	ownerID := ownerPeer.GetPeerID()

	// Register the owner peer on the bus and create a separate unpinned signer.
	releaseOwnerPeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(le, ownerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOwnerPeer)
	_, unpinnedKey, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}

	// Build three real UnixFS OS images: baseline A, edited-option B (with
	// /etc/spacewave-option-trace and /boot-set/kernel.ver), and broken C.
	initBytes := []byte("spacewave-init-fixture-v1")
	brokenInitBytes := append(append([]byte(nil), initBytes...), 'x')
	busyboxBytes := []byte("busybox-fixture-v1")
	const optionTraceContent = "BR2_PACKAGE_JQ=y\nCONFIG_WIREGUARD=m\n"
	imageA := writeOSImage(t, ctx, tb.Engine, "os/image/a", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v1\n",
	})
	imageB := writeOSImage(t, ctx, tb.Engine, "os/image/b", initBytes, busyboxBytes, map[string]string{
		"etc/spacewave-option-trace": optionTraceContent,
		"boot-set/kernel.ver":        "v2\n",
	})
	imageC := writeOSImage(t, ctx, tb.Engine, "os/image/c", brokenInitBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v3\n",
	})

	// Open a Forge storage stage and export B and C into image trees for os/image/sign.
	stage, err := tb.WorldState.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stage.Release)
	prepHandle := &journeyExecHandle{uniqueID: "prep", peerID: ownerID, storage: stage, ts: timestamp.Now()}
	imageBTree := exportImageTree(t, ctx, le, tb.Engine, prepHandle, imageB)
	imageCTree := exportImageTree(t, ctx, le, tb.Engine, prepHandle, imageC)

	// Optional rehearsal ON (mismatched receipt): os/image/sign must refuse.
	badReceipt := storeReceiptTree(t, ctx, prepHandle, imageA.GetRootRef())
	if _, err := runSignAndPublish(t, ctx, le, tb, stage, ownerID, imageBTree, badReceipt); err == nil || !strings.Contains(err.Error(), "not the image's root") {
		t.Fatalf("expected mismatched rehearsal receipt error, got %v", err)
	}

	// Optional rehearsal ON (matching receipt): os/image/sign + publish succeed.
	goodReceipt := storeReceiptTree(t, ctx, prepHandle, imageB.GetRootRef())
	relB, err := runSignAndPublish(t, ctx, le, tb, stage, ownerID, imageBTree, goodReceipt)
	if err != nil {
		t.Fatalf("rehearsed sign+publish B failed: %v", err)
	}

	// Optional rehearsal OFF (omitted rehearsed input): sign + publish succeed.
	relC, err := runSignAndPublish(t, ctx, le, tb, stage, ownerID, imageCTree, nil)
	if err != nil {
		t.Fatalf("optional-rehearsal-skipped sign+publish C failed: %v", err)
	}

	// Seed A into the Device's local image store.
	system := filepath.Join(t.TempDir(), "image")
	cs, err := tb.Engine.BuildStorageCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := boot.ExportImage(ctx, le, system, cs.GetBlockStore(), imageA); err != nil {
		cs.Release()
		t.Fatal(err)
	}
	cs.Release()

	// Authorize A as the accepted revision using ownerPeer's key.
	ownerKey, err := ownerPeer.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	authA, err := os_image.SignImage(ownerKey, imageA)
	if err != nil {
		t.Fatal(err)
	}
	if err := boot.AuthorizeImage(ctx, le, system, authA, imageA); err != nil {
		t.Fatal(err)
	}

	// Prepare daemon socket directory, pinned signers, boot-set dir, and fixture data.
	data, err := os.MkdirTemp("", "os-journey-data")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	if err := os.MkdirAll(filepath.Join(data, "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	pinned := []peer.ID{ownerID}
	if err := os_image.WriteSigners(filepath.Join(data, "pinned-signers"), pinned); err != nil {
		t.Fatal(err)
	}
	fixtureFile := filepath.Join(data, "user-fixture.txt")
	if err := os.WriteFile(fixtureFile, []byte("keep-across-rollback"), 0o600); err != nil {
		t.Fatal(err)
	}
	bootSetDir := t.TempDir()

	// Compile the os/system Flowgraph node with reboot_policy=manual.
	const releaseKey = "os/release"
	var nt os_system.NodeType
	compiled, err := nt.Compile(ctx, &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID: tb.EngineID,
		Node: &s4wave_flowgraph.FlowgraphNode{
			ObjectKey:  releaseKey,
			Reads:      true,
			Parameters: map[string]string{os_system.RebootPolicyParameter: "manual"},
		},
	})
	if err != nil {
		t.Fatalf("os/system Compile: %v", err)
	}
	sysConf := compiled["system"].(*os_system.Config)
	node := os_system_controller.NewController(le, tb.Bus, sysConf)
	releaseNode, err := tb.Bus.AddController(ctx, node, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseNode)

	// Serve os.system over the daemon Unix socket and watch revision reports.
	sockPath := filepath.Join(data, "daemon", "spacewave.sock")
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	srv := srpc.NewServer(srpc.NewMux(os_system.NewInvoker(tb.Bus)))
	go func() {
		for {
			nc, err := lis.Accept()
			if err != nil {
				return
			}
			mc, err := srpc.NewMuxedConn(nc, false, nil)
			if err != nil {
				_ = nc.Close()
				continue
			}
			go func() { _ = srv.AcceptMuxedConn(ctx, mc) }()
		}
	}()
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := srpc.NewClientWithConn(conn, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	stagerClient := os_system_stager.NewSRPCStagerClient(client)
	revStrm, err := stagerClient.WatchRevision(ctx, &os_system_stager.WatchRevisionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan *os_system_stager.Revision, 64)
	go func() {
		defer close(reports)
		for {
			r, err := revStrm.Recv()
			if err != nil {
				return
			}
			reports <- r
		}
	}()
	expect := func(want *os_system_stager.Revision) {
		// Wait until the reported revision matches want.
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case r, ok := <-reports:
				if !ok {
					t.Fatal("revision watch closed")
				}
				if r.EqualVT(want) {
					return
				}
			case <-deadline:
				t.Fatalf("node never reported %v", want)
			}
		}
	}

	// Start RunStageRelease, verify unpinned refusal, manual hold before
	// boot-set or trial commit, refusal by deletion, and approval via RequestReboot.
	stageDone := make(chan error, 1)
	go func() {
		stageDone <- boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:])
	}()
	expect(&os_system_stager.Revision{Accepted: imageA.GetRootRef()})
	unpinnedAuth, err := os_image.SignImage(unpinnedKey, imageB)
	if err != nil {
		t.Fatal(err)
	}
	unpinnedRel, err := os_release.NewRelease(unpinnedAuth)
	if err != nil {
		t.Fatal(err)
	}
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, unpinnedRel); err != nil {
		t.Fatal(err)
	}
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB); err != nil {
		t.Fatal(err)
	}
	expect(&os_system_stager.Revision{
		Accepted: imageA.GetRootRef(),
		Update:   &os_system_stager.Revision_ReadyToReboot{ReadyToReboot: imageB.GetRootRef()},
	})

	// Before approval, no trial-slot selector or bs-* slot may exist and SelectRevision stays on A.
	if _, err := os.Stat(filepath.Join(bootSetDir, "trial-slot")); !os.IsNotExist(err) {
		t.Fatalf("boot-set trial-slot written before manual approval: %v", err)
	}
	dirAdapter, err := boot.NewDirectoryBootSetAdapter(bootSetDir)
	if err != nil {
		t.Fatal(err)
	}
	if ts, err := dirAdapter.TrialSlot(); err != nil || ts != "" {
		t.Fatalf("boot-set trial slot written before manual approval: %q err=%v", ts, err)
	}
	sel, err := boot.SelectRevision(ctx, le, system, pinned)
	if err != nil || sel.OnTrial() || !sel.Image.EqualVT(imageA) {
		t.Fatalf("expected accepted A before approval, got sel=%v err=%v", sel, err)
	}

	// Reject empty or mismatched RequestReboot, then approve B explicitly.
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{}); err == nil {
		t.Fatal("expected empty RequestReboot to be refused")
	}
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: imageA.GetRootRef()}); err == nil {
		t.Fatal("expected mismatched RequestReboot(A) to be refused while B is current")
	}
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: imageB.GetRootRef()}); err != nil {
		t.Fatal(err)
	}
	if err := <-stageDone; err != nil {
		t.Fatalf("RunStageRelease for B: %v", err)
	}
	slotB, err := dirAdapter.TrialSlot()
	if err != nil || slotB == "" {
		t.Fatalf("expected staged trial slot for B, got %q err=%v", slotB, err)
	}
	bootVer, err := os.ReadFile(filepath.Join(bootSetDir, slotB, "kernel.ver"))
	if err != nil || string(bootVer) != "v2\n" {
		t.Fatalf("staged boot-set %s/kernel.ver = %q, err=%v", slotB, string(bootVer), err)
	}
	sel, err = boot.SelectRevision(ctx, le, system, pinned)
	if err != nil || !sel.OnTrial() || !sel.Image.EqualVT(imageB) {
		t.Fatalf("expected trial B, got sel=%v err=%v", sel, err)
	}

	// Verify workload integrity and the traced edited option inside B, then accept.
	gotWorkloadB := readStoreFile(t, ctx, le, system, sel.Image, "workload")
	if !bytes.Equal(gotWorkloadB, initBytes) {
		t.Fatalf("image B workload mismatch: got %q, want %q", gotWorkloadB, initBytes)
	}
	gotOpt := readStoreFile(t, ctx, le, system, sel.Image, "etc/spacewave-option-trace")
	if string(gotOpt) != optionTraceContent {
		t.Fatalf("traced option = %q, want %q", string(gotOpt), optionTraceContent)
	}
	if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{
		Available:       true,
		Slot:            slotB,
		TrybootVerified: true,
		Source:          "test-evidence",
	}); err != nil {
		t.Fatal(err)
	}
	if act, err := dirAdapter.ActiveSlot(); err != nil || act != slotB {
		t.Fatalf("expected active slot %q after accept B, got %q err=%v", slotB, act, err)
	}

	// Publish broken C (signed without rehearsal), approve reboot, boot C on
	// trial, observe VerifyImage failure, and verify rollback restores B and
	// preserves both the traced option and fixture data intact.
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relC); err != nil {
		t.Fatal(err)
	}
	stageDone2 := make(chan error, 1)
	go func() {
		stageDone2 <- boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:])
	}()
	expect(&os_system_stager.Revision{
		Accepted: imageB.GetRootRef(),
		Update:   &os_system_stager.Revision_ReadyToReboot{ReadyToReboot: imageC.GetRootRef()},
	})
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: imageC.GetRootRef()}); err != nil {
		t.Fatal(err)
	}
	if err := <-stageDone2; err != nil {
		t.Fatalf("RunStageRelease for C: %v", err)
	}
	slotC, err := dirAdapter.TrialSlot()
	if err != nil || slotC == "" || slotC == slotB {
		t.Fatalf("expected distinct staged trial slot for C, got %q (slotB=%q) err=%v", slotC, slotB, err)
	}

	// Boot broken trial C and confirm its workload mismatches the boot-set init.
	sel, err = boot.SelectRevision(ctx, le, system, pinned)
	if err != nil || !sel.OnTrial() || !sel.Image.EqualVT(imageC) {
		t.Fatalf("expected trial C, got sel=%v err=%v", sel, err)
	}
	gotWorkloadC := readStoreFile(t, ctx, le, system, sel.Image, "workload")
	if bytes.Equal(gotWorkloadC, initBytes) {
		t.Fatal("expected broken trial C workload to mismatch boot-set init")
	}

	// Next boot rolls back broken C to accepted B, removes trial-slot and
	// retires failed slotC while keeping active slotB (B), option trace, and fixture intact.
	sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
	if err != nil || sel.OnTrial() || !sel.Image.EqualVT(imageB) {
		t.Fatalf("expected rollback to B, got sel=%v err=%v", sel, err)
	}
	if _, err := os.Stat(filepath.Join(bootSetDir, "trial-slot")); !os.IsNotExist(err) {
		t.Fatalf("expected rollback to remove trial-slot selector, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(bootSetDir, slotC)); !os.IsNotExist(err) {
		t.Fatalf("expected rollback to retire failed %s, got err=%v", slotC, err)
	}
	if gotActive, err := os.ReadFile(filepath.Join(bootSetDir, slotB, "kernel.ver")); err != nil || string(gotActive) != "v2\n" {
		t.Fatalf("active %s/kernel.ver after rollback = %q, err=%v", slotB, string(gotActive), err)
	}
	gotOptAfterRollback := readStoreFile(t, ctx, le, system, sel.Image, "etc/spacewave-option-trace")
	if string(gotOptAfterRollback) != optionTraceContent {
		t.Fatalf("traced option after rollback = %q, want %q", string(gotOptAfterRollback), optionTraceContent)
	}
	gotFixture, err := os.ReadFile(fixtureFile)
	if err != nil || string(gotFixture) != "keep-across-rollback" {
		t.Fatalf("fixture file = %q, err=%v", string(gotFixture), err)
	}
}

// readStoreFile opens the read-only image.s4wave store in system and reads
// relPath from image's UnixFS root tree.
func readStoreFile(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	system string,
	image *bucket.ObjectRef,
	relPath string,
) []byte {
	// Open the image store read-only and configure the image's block transformer.
	t.Helper()
	vol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{
		Path:          filepath.Join(system, "image.s4wave"),
		NoGenerateKey: true,
		ReadOnly:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer vol.Close() //nolint:errcheck

	// Bind a lookup cursor to the image bucket using its inline transform.
	sfs := transform_all.BuildFactorySet()
	xfrm, err := block_transform.NewTransformerForHead(controller.ConstructOpts{Logger: le}, sfs, image)
	if err != nil {
		t.Fatal(err)
	}
	head := &bucket.ObjectRef{
		BucketId:              "image",
		RootRef:               image.GetRootRef(),
		TransformConfId:       image.GetTransformConfId(),
		EarlierTransformConfs: image.GetEarlierTransformConfs(),
	}
	cs := bucket_lookup.NewCursor(ctx, nil, le, sfs, vol, xfrm, head, &bucket.BucketOpArgs{BucketId: "image"}, image.GetTransformConf())
	defer cs.Release()

	// Mount a read-only UnixFS handle over cs and open relPath.
	fs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cs, nil)
	h, err := unixfs.NewFSHandle(fs)
	if err != nil {
		fs.Release()
		t.Fatal(err)
	}
	defer h.Release()

	// Read and return the file bytes from the verified UnixFS tree.
	f, err := unixfs_iofs.NewFS(ctx, h).Open(relPath)
	if err != nil {
		t.Fatalf("open %q: %v", relPath, err)
	}
	defer f.Close() //nolint:errcheck
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read %q: %v", relPath, err)
	}
	return data
}

// TestBootSetPublishCrashBoundaries exercises crash and fault-injection recovery
// at every boundary around boot-set staging, trial publication, rollback, and
// trial acceptance for both DirectoryBootSetAdapter and Pi4BootSetAdapter:
//  1. Boot-set staging failure before PublishTrial leaves trial unpublished so
//     retries succeed without hitting "a trial is pending".
//  2. Ambiguous unmanaged trial/ (no durable provenance) is preserved untouched
//     by SelectRevisionWithBootSet, and RunStageRelease refuses to overwrite it.
//  3. Real crash after boot-set staging and before PublishTrial (trial/ carries
//     durable provenance for B != A) is cleanly discarded on boot while active/
//     stays intact.
//  4. Crash after PublishTrial preserves the staged trial boot set so the next
//     boot enters trial cleanly; failed trial rollback removes it symmetrically.
//  5. F1 fault injection: AcceptBootSet failure (read-only bootSetDir) is
//     propagated rather than swallowed, preserves trial/, and self-heals on the
//     next boot via SelectRevisionWithBootSet promoting trial/ to active/.
//     Corrupted trial/ claiming accepted is preserved untouched; Pi 4
//     interrupted promotion (trial already renamed to active, tryboot.txt left
//     behind) finalizes cleanly.
//  6. Direct RunAcceptTrial with explicit bootSetDir resolves the accepted
//     image's transform from image.s4wave and promotes trial/ to active/.
func TestBootSetPublishCrashBoundaries(t *testing.T) {
	// Opt into immutable FAT boot-set selector updates for crash-boundary tests.
	t.Setenv(boot.BootSetSelectorEnv, "1")

	// Start an isolated Space with baseline A, trial B (rollback), good C, and good D.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Generate the Space owner's signing key and peer ID.
	ownerPeer, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	ownerKey, err := ownerPeer.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ownerID := ownerPeer.GetPeerID()
	pinned := []peer.ID{ownerID}

	// Build images A (v1), B (v2), C (v3), and D (v4).
	initBytes := []byte("init-boundary-fixture")
	busyboxBytes := []byte("busybox-boundary-fixture")
	imageA := writeOSImage(t, ctx, tb.Engine, "os/image/boundary-a", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v1\n",
	})
	imageB := writeOSImage(t, ctx, tb.Engine, "os/image/boundary-b", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v2\n",
	})
	imageC := writeOSImage(t, ctx, tb.Engine, "os/image/boundary-c", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v3\n",
	})
	imageD := writeOSImage(t, ctx, tb.Engine, "os/image/boundary-d", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v4\n",
	})

	// Sign all four images with the pinned owner key.
	authA, err := os_image.SignImage(ownerKey, imageA)
	if err != nil {
		t.Fatal(err)
	}
	authB, err := os_image.SignImage(ownerKey, imageB)
	if err != nil {
		t.Fatal(err)
	}
	authC, err := os_image.SignImage(ownerKey, imageC)
	if err != nil {
		t.Fatal(err)
	}
	authD, err := os_image.SignImage(ownerKey, imageD)
	if err != nil {
		t.Fatal(err)
	}

	// Run all boundaries for both Directory and Pi 4 boot-set layouts.
	for _, layout := range []string{"directory", "pi4"} {
		t.Run(layout, func(t *testing.T) {
			// Seed A into a fresh local image store and authorize it.
			system := filepath.Join(t.TempDir(), "image")
			cs, err := tb.Engine.BuildStorageCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := boot.ExportImage(ctx, le, system, cs.GetBlockStore(), imageA); err != nil {
				cs.Release()
				t.Fatal(err)
			}
			cs.Release()
			if err := boot.AuthorizeImage(ctx, le, system, authA, imageA); err != nil {
				t.Fatal(err)
			}

			// Prepare a short daemon socket directory and pinned signers.
			data, err := os.MkdirTemp("", "os-bs-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(data) })
			if err := os.MkdirAll(filepath.Join(data, "daemon"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os_image.WriteSigners(filepath.Join(data, "pinned-signers"), pinned); err != nil {
				t.Fatal(err)
			}

			// Publish B as an AUTO_LATEST release over a local os/system node.
			releaseKey := "os/release/" + layout
			relB, err := os_release.NewRelease(authB)
			if err != nil {
				t.Fatal(err)
			}
			if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB); err != nil {
				t.Fatal(err)
			}
			node := os_system_controller.NewController(le, tb.Bus, &os_system.Config{
				EngineId:  tb.EngineID,
				ObjectKey: releaseKey,
			})
			releaseNode, err := tb.Bus.AddController(ctx, node, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(releaseNode)

			// Listen on the daemon Unix socket with the os.system fallback invoker.
			sockPath := filepath.Join(data, "daemon", "spacewave.sock")
			lis, err := net.Listen("unix", sockPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lis.Close() })
			srv := srpc.NewServer(srpc.NewMux(os_system.NewInvoker(tb.Bus)))
			go func() {
				for {
					nc, err := lis.Accept()
					if err != nil {
						return
					}
					mc, err := srpc.NewMuxedConn(nc, false, nil)
					if err != nil {
						_ = nc.Close()
						continue
					}
					go func() { _ = srv.AcceptMuxedConn(ctx, mc) }()
				}
			}()

			// Boundary 1: Boot-set staging failure (bootSetDir points to a regular
			// file) must return an error without publishing trialRoot so retry works.
			badBootSet := filepath.Join(t.TempDir(), "not-a-dir")
			if err := os.WriteFile(badBootSet, []byte("block-mkdir"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, badBootSet)[1:]); err == nil {
				t.Fatal("expected RunStageRelease to fail when bootSetDir is unwritable")
			}
			sel, err := boot.SelectRevisionWithBootSet(ctx, le, system, "", pinned)
			if err != nil || sel.OnTrial() || !sel.Image.EqualVT(imageA) {
				t.Fatalf("Boundary 1 leaked trialRoot after boot-set error: sel=%v err=%v", sel, err)
			}

			// Prepare a valid bootSetDir starting from legacy active/ (v1) + Pi 4 config.txt.
			bootSetDir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(bootSetDir, "active"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bootSetDir, "active", "kernel.ver"), []byte("v1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if layout == "pi4" {
				if err := os.WriteFile(filepath.Join(bootSetDir, "config.txt"), []byte("arm_64bit=1\n[cm4]\notg_mode=1\n[all]\nos_prefix=active/\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			trialSelName := "trial-slot"
			if layout == "pi4" {
				trialSelName = "tryboot.txt"
			}
			readActiveSlot := func() string {
				t.Helper()
				if layout == "pi4" {
					a, err := boot.NewPi4BootSetAdapter(bootSetDir)
					if err != nil {
						t.Fatal(err)
					}
					act, err := a.ActiveSlot()
					if err != nil {
						t.Fatalf("Pi4 ActiveSlot err=%v", err)
					}
					return act
				}
				a, err := boot.NewDirectoryBootSetAdapter(bootSetDir)
				if err != nil {
					t.Fatal(err)
				}
				act, err := a.ActiveSlot()
				if err != nil {
					t.Fatalf("Dir ActiveSlot err=%v", err)
				}
				return act
			}
			readSlots := func() (activeSlot, trialSlot string) {
				t.Helper()
				act := readActiveSlot()
				if layout == "pi4" {
					a, err := boot.NewPi4BootSetAdapter(bootSetDir)
					if err != nil {
						t.Fatal(err)
					}
					tr, err := a.TrialSlot()
					if err != nil {
						t.Fatalf("Pi4 TrialSlot err=%v", err)
					}
					return act, tr
				}
				a, err := boot.NewDirectoryBootSetAdapter(bootSetDir)
				if err != nil {
					t.Fatal(err)
				}
				tr, err := a.TrialSlot()
				if err != nil {
					t.Fatalf("Dir TrialSlot err=%v", err)
				}
				return act, tr
			}
			assertFirmwareBootable := func(label, wantSlot, wantVer string) {
				// Simulate firmware cold boot before recovery runs: active selector
				// MUST point to a complete, intact slot directory holding wantVer.
				t.Helper()
				gotSlot := readActiveSlot()
				if gotSlot != wantSlot {
					t.Fatalf("%s firmware active slot=%q, want %q", label, gotSlot, wantSlot)
				}
				gotVer, err := os.ReadFile(filepath.Join(bootSetDir, gotSlot, "kernel.ver"))
				if err != nil || string(gotVer) != wantVer {
					t.Fatalf("%s firmware slot %s/kernel.ver=%q want %q err=%v", label, gotSlot, string(gotVer), wantVer, err)
				}
			}
			stageProvenSlotForRoot := func(target *bucket.ObjectRef) string {
				// Stage target's /boot-set via the real adapter with durable provenance.
				t.Helper()
				vol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{
					Path:          filepath.Join(system, "image.s4wave"),
					NoGenerateKey: true,
					ReadOnly:      true,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = vol.Close() }()
				sfs := transform_all.BuildFactorySet()
				xfrm, err := block_transform.NewTransformerForHead(controller.ConstructOpts{Logger: le}, sfs, target)
				if err != nil {
					t.Fatal(err)
				}
				head := &bucket.ObjectRef{
					BucketId:              "image",
					RootRef:               target.GetRootRef(),
					TransformConfId:       target.GetTransformConfId(),
					EarlierTransformConfs: target.GetEarlierTransformConfs(),
				}
				bcs := bucket_lookup.NewCursor(ctx, nil, le, sfs, vol, xfrm, head, &bucket.BucketOpArgs{BucketId: "image"}, target.GetTransformConf())
				defer bcs.Release()
				fs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, bcs, nil)
				h, err := unixfs.NewFSHandle(fs)
				if err != nil {
					fs.Release()
					t.Fatal(err)
				}
				defer h.Release()

				var adapter boot.BootSetAdapter
				if layout == "pi4" {
					adapter, err = boot.NewPi4BootSetAdapter(bootSetDir)
				} else {
					adapter, err = boot.NewDirectoryBootSetAdapter(bootSetDir)
				}
				if err != nil {
					t.Fatal(err)
				}
				staged, err := boot.StageBootSetIfChangedForRoot(ctx, nil, h, target.GetRootRef().MarshalString(), adapter)
				if err != nil || !staged {
					t.Fatalf("StageBootSetIfChangedForRoot(%s): staged=%v err=%v", target.GetRootRef().MarshalString(), staged, err)
				}
				_, tr := readSlots()
				return tr
			}

			// Boundary 2A: Ambiguous unmanaged legacy trial/ (no selector) must be
			// preserved untouched on boot, and RunStageRelease must refuse to overwrite it.
			if err := os.MkdirAll(filepath.Join(bootSetDir, "trial"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bootSetDir, "trial", "kernel.ver"), []byte("unmanaged\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			assertFirmwareBootable("Boundary 2A pre-boot", "active", "v1\n")
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || sel.RebootRequired || !sel.Image.EqualVT(imageA) {
				t.Fatalf("Boundary 2A did not serve accepted A cleanly: sel=%v err=%v", sel, err)
			}
			if got, err := os.ReadFile(filepath.Join(bootSetDir, "trial", "kernel.ver")); err != nil || string(got) != "unmanaged\n" {
				t.Fatalf("Boundary 2A destroyed ambiguous unmanaged trial/: got=%q err=%v", string(got), err)
			}
			if err := boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:]); err == nil {
				t.Fatal("Boundary 2A expected RunStageRelease to refuse overwriting ambiguous trial/")
			}
			if got, err := os.ReadFile(filepath.Join(bootSetDir, "trial", "kernel.ver")); err != nil || string(got) != "unmanaged\n" {
				t.Fatalf("Boundary 2A RunStageRelease clobbered ambiguous trial/: got=%q err=%v", string(got), err)
			}
			if err := os.RemoveAll(filepath.Join(bootSetDir, "trial")); err != nil {
				t.Fatal(err)
			}

			// Boundary 2B (F1): Interrupted write (stage-*) and crash mid-cleanup
			// (trash-*) leave active/ bootable and are cleaned cleanly on boot.
			for _, scratch := range []string{"stage-interrupted", "trash-interrupted"} {
				p := filepath.Join(bootSetDir, scratch)
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(p, "kernel.ver"), []byte("half-written"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			assertFirmwareBootable("Boundary 2B interrupted scratch", "active", "v1\n")
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || sel.RebootRequired || !sel.Image.EqualVT(imageA) {
				t.Fatalf("Boundary 2B did not serve accepted A: sel=%v err=%v", sel, err)
			}
			for _, scratch := range []string{"stage-interrupted", "trash-interrupted"} {
				if _, err := os.Stat(filepath.Join(bootSetDir, scratch)); !os.IsNotExist(err) {
					t.Fatalf("Boundary 2B did not clean %s: %v", scratch, err)
				}
			}

			// Boundary 2C: Real crash after staging immutable slotB + trial selector
			// (with provenance for B != A) and before PublishTrial leaves firmware
			// booting active/ (v1); next boot proves slotB belongs to B != A, clears
			// trial selector first, and retires slotB cleanly.
			orphanSlotB := stageProvenSlotForRoot(imageB)
			assertFirmwareBootable("Boundary 2C pre-boot", "active", "v1\n")
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || sel.RebootRequired || !sel.Image.EqualVT(imageA) {
				t.Fatalf("Boundary 2C did not serve accepted A: sel=%v err=%v", sel, err)
			}
			if _, err := os.Stat(filepath.Join(bootSetDir, trialSelName)); !os.IsNotExist(err) {
				t.Fatalf("Boundary 2C left proven-orphan %s: %v", trialSelName, err)
			}
			if _, err := os.Stat(filepath.Join(bootSetDir, orphanSlotB)); !os.IsNotExist(err) {
				t.Fatalf("Boundary 2C left proven-orphan %s: %v", orphanSlotB, err)
			}

			// Boundary 3 + F3 (fail-closed on untried boot set & unavailable evidence):
			// Stage B into immutable slotB, verify:
			//  3a) Unavailable evidence -> SelectRevisionWithBootSet sets TrialBootMismatch
			//      and AcceptTrialWithBootSet refuses BEFORE AcceptTrial.
			//  3b) Cold boot of old active/ slot -> AcceptTrialWithBootSetEvidence refuses
			//      with ErrUntriedBootSet BEFORE AcceptTrial.
			//  3c) On Pi 4, os_prefix=slotB with tryboot=0 -> refuses BEFORE AcceptTrial.
			//  3d) Corrupted slotB even with matching running-slot evidence -> refuses
			//      BEFORE AcceptTrial so next boot rolls back cleanly to A without
			//      deleting corrupted slotB.
			if err := boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:]); err != nil {
				t.Fatalf("Boundary 3 RunStageRelease: %v", err)
			}
			_, slotB := readSlots()
			assertFirmwareBootable("Boundary 3 active before trial", "active", "v1\n")
			if got, err := os.ReadFile(filepath.Join(bootSetDir, slotB, "kernel.ver")); err != nil || string(got) != "v2\n" {
				t.Fatalf("Boundary 3 staged %s/kernel.ver=%q err=%v", slotB, string(got), err)
			}

			// 3a: Cold boot / unavailable evidence fails closed at selection and pre-accept.
			sel, err = boot.SelectRevisionWithBootSetEvidence(ctx, le, system, bootSetDir, pinned, boot.BootSlotEvidence{Available: false, Source: "unavailable"})
			if err != nil || !sel.OnTrial() || !sel.Image.EqualVT(imageB) {
				t.Fatalf("Boundary 3a did not enter trial B: sel=%v err=%v", sel, err)
			}
			if !sel.TrialBootMismatch {
				t.Fatal("Boundary 3a (F3) expected TrialBootMismatch=true when running-slot evidence is unavailable")
			}
			if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{Available: false, Source: "unavailable"}); err == nil {
				t.Fatal("Boundary 3a expected AcceptTrialWithBootSetEvidence to fail closed when evidence is unavailable")
			}

			// 3b: Cold boot of active/ (old slot) refuses BEFORE AcceptTrial.
			if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{
				Available:       true,
				Slot:            "active",
				TrybootVerified: false,
				RequiresTryboot: layout == "pi4",
				Source:          "test-cold-boot",
			}); err == nil {
				t.Fatal("Boundary 3b expected AcceptTrialWithBootSetEvidence to reject untried slotB when running active/")
			}

			// 3c: Pi 4 with os_prefix=slotB but bootloader/tryboot=0 refuses BEFORE AcceptTrial.
			if layout == "pi4" {
				if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{
					Available:       true,
					Slot:            slotB,
					TrybootVerified: false,
					RequiresTryboot: true,
					Source:          "pi4-devicetree",
				}); err == nil {
					t.Fatal("Boundary 3c expected Pi 4 tryboot=0 to fail closed BEFORE AcceptTrial")
				}
			}

			// 3d: Corrupted slotB refuses even with valid running-slot evidence BEFORE AcceptTrial.
			if err := os.WriteFile(filepath.Join(bootSetDir, slotB, "kernel.ver"), []byte("corrupted-before-accept\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{
				Available:       true,
				Slot:            slotB,
				TrybootVerified: true,
				RequiresTryboot: layout == "pi4",
				Source:          "test-verified",
			}); err == nil {
				t.Fatal("Boundary 3d expected AcceptTrialWithBootSetEvidence to refuse corrupted trial slot BEFORE accepting root")
			}

			// Boundary 4: Because all four pre-accept checks refused BEFORE committing
			// accepted=B, next boot rolls back cleanly to accepted A while preserving
			// the corrupted slotB untouched (never deleting uncertain data).
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || sel.RebootRequired || !sel.Image.EqualVT(imageA) {
				t.Fatalf("Boundary 4 did not roll back to A after pre-accept refusal: sel=%v err=%v", sel, err)
			}
			assertFirmwareBootable("Boundary 4 post-rollback", "active", "v1\n")
			if got, err := os.ReadFile(filepath.Join(bootSetDir, slotB, "kernel.ver")); err != nil || string(got) != "corrupted-before-accept\n" {
				t.Fatalf("Boundary 4 deleted corrupted %s: got=%q err=%v", slotB, string(got), err)
			}
			_ = os.RemoveAll(filepath.Join(bootSetDir, slotB))
			_ = os.Remove(filepath.Join(bootSetDir, trialSelName))

			// Boundary 5 (F1 + F2 + F5): Unsupported legacy trial/ (with legacy
			// selector pointing to trial/ AND malformed .spacewave-boot-set) MUST be
			// rejected BEFORE ANY MUTATION and BEFORE AcceptTrial commits accepted=C,
			// preserving all legacy files untouched!
			csC, err := tb.Engine.BuildStorageCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := boot.StageRevision(ctx, le, system, csC.GetBlockStore(), authC, imageC); err != nil {
				csC.Release()
				t.Fatalf("Boundary 5 StageRevision C (simulating legacy producer): %v", err)
			}
			csC.Release()
			if err := os.MkdirAll(filepath.Join(bootSetDir, "trial"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bootSetDir, "trial", "kernel.ver"), []byte("v3\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bootSetDir, "trial", ".spacewave-boot-set"), []byte("corrupt-legacy-meta\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			legacySelContent := "trial\n"
			if layout == "pi4" {
				legacySelContent = "os_prefix=trial/\n"
			}
			if err := os.WriteFile(filepath.Join(bootSetDir, trialSelName), []byte(legacySelContent), 0o644); err != nil {
				t.Fatal(err)
			}
			sel, err = boot.SelectRevisionWithBootSetEvidence(ctx, le, system, bootSetDir, pinned, boot.BootSlotEvidence{
				Available:       true,
				Slot:            "trial",
				TrybootVerified: true,
				RequiresTryboot: layout == "pi4",
				Source:          "test-legacy",
			})
			if err != nil || !sel.OnTrial() || !sel.Image.EqualVT(imageC) {
				t.Fatalf("Boundary 5 did not enter trial C: sel=%v err=%v", sel, err)
			}
			if !sel.TrialBootMismatch {
				t.Fatal("Boundary 5 expected unsupported legacy trial/ to set TrialBootMismatch=true")
			}
			if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{
				Available:       true,
				Slot:            "trial",
				TrybootVerified: true,
				RequiresTryboot: layout == "pi4",
				Source:          "test-legacy",
			}); err == nil {
				t.Fatal("Boundary 5 expected unsupported legacy trial/ to be rejected BEFORE AcceptTrial")
			}
			// Verify ZERO mutations: legacy trial/, selector, and active/ are untouched,
			// and next boot rolls back C to accepted A!
			if got, err := os.ReadFile(filepath.Join(bootSetDir, "trial", "kernel.ver")); err != nil || string(got) != "v3\n" {
				t.Fatalf("Boundary 5 deleted or altered legacy trial/: got=%q err=%v", string(got), err)
			}
			if got, err := os.ReadFile(filepath.Join(bootSetDir, trialSelName)); err != nil || string(got) != legacySelContent {
				t.Fatalf("Boundary 5 deleted or altered legacy %s: got=%q err=%v", trialSelName, string(got), err)
			}
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || !sel.Image.EqualVT(imageA) {
				t.Fatalf("Boundary 5 expected rollback to accepted A after legacy refusal: sel=%v err=%v", sel, err)
			}
			assertFirmwareBootable("Boundary 5 after legacy refusal", "active", "v1\n")
			if got, err := os.ReadFile(filepath.Join(bootSetDir, "trial", "kernel.ver")); err != nil || string(got) != "v3\n" {
				t.Fatalf("Boundary 5 rollback deleted legacy trial/: got=%q err=%v", string(got), err)
			}
			_ = os.RemoveAll(filepath.Join(bootSetDir, "trial"))
			_ = os.Remove(filepath.Join(bootSetDir, trialSelName))

			// Boundary 6 (Verified trial acceptance + F3 recovery reboot):
			// Stage D (v4) into immutable slotD, verify matching running-slot
			// evidence clears TrialBootMismatch, simulate power cut between
			// AcceptTrial and AcceptBootSet, verify next boot promotes selector
			// to slotD AND sets sel.RebootRequired=true, and simulated reboot into
			// slotD returns RebootRequired=false while preserving legacy active/!
			relD, err := os_release.NewRelease(authD)
			if err != nil {
				t.Fatal(err)
			}
			if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relD); err != nil {
				t.Fatal(err)
			}
			if err := boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:]); err != nil {
				t.Fatalf("Boundary 6 RunStageRelease D: %v", err)
			}
			_, slotD := readSlots()
			assertFirmwareBootable("Boundary 6 before accept", "active", "v1\n")
			sel, err = boot.SelectRevisionWithBootSetEvidence(ctx, le, system, bootSetDir, pinned, boot.BootSlotEvidence{
				Available:       true,
				Slot:            slotD,
				TrybootVerified: true,
				RequiresTryboot: layout == "pi4",
				Source:          "test-verified",
			})
			if err != nil || !sel.OnTrial() || sel.TrialBootMismatch || !sel.Image.EqualVT(imageD) {
				t.Fatalf("Boundary 6 expected verified trial D with TrialBootMismatch=false: sel=%v err=%v", sel, err)
			}
			if err := boot.AcceptTrial(ctx, le, system, sel); err != nil {
				t.Fatalf("Boundary 6 AcceptTrial D (simulating power cut before selector flip): %v", err)
			}
			assertFirmwareBootable("Boundary 6 cold boot before recovery", "active", "v1\n")
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || !sel.Image.EqualVT(imageD) {
				t.Fatalf("Boundary 6 recovery boot did not select accepted D: sel=%v err=%v", sel, err)
			}
			if !sel.RebootRequired {
				t.Fatal("Boundary 6 (F3) expected RebootRequired=true after boot-time selector promotion")
			}
			assertFirmwareBootable("Boundary 6 after recovery promotion", slotD, "v4\n")
			if _, err := os.Stat(filepath.Join(bootSetDir, trialSelName)); !os.IsNotExist(err) {
				t.Fatalf("Boundary 6 left %s after recovery promotion: %v", trialSelName, err)
			}

			// Simulated reboot into newly promoted slotD: RebootRequired must now be false
			// and legacy active/ (v1) remains preserved untouched on disk.
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || sel.RebootRequired || !sel.Image.EqualVT(imageD) {
				t.Fatalf("Boundary 6 post-reboot expected accepted D with RebootRequired=false: sel=%v err=%v", sel, err)
			}
			if got, err := os.ReadFile(filepath.Join(bootSetDir, "active", "kernel.ver")); err != nil || string(got) != "v1\n" {
				t.Fatalf("Boundary 6 legacy active/kernel.ver=%q want v1 err=%v", string(got), err)
			}

			// Boundary 6b: Power cut AFTER selector flip and BEFORE trial-selector
			// removal (activeSlot == trialSlot == slotD): next boot clears redundant
			// trial selector and does NOT request another reboot (RebootRequired=false).
			if layout == "pi4" {
				if err := os.WriteFile(filepath.Join(bootSetDir, "tryboot.txt"), []byte("os_prefix="+slotD+"/\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(bootSetDir, "trial-slot"), []byte(slotD+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || sel.RebootRequired || !sel.Image.EqualVT(imageD) {
				t.Fatalf("Boundary 6b post-flip cleanup expected RebootRequired=false: sel=%v err=%v", sel, err)
			}
			if _, err := os.Stat(filepath.Join(bootSetDir, trialSelName)); !os.IsNotExist(err) {
				t.Fatalf("Boundary 6b did not clear redundant %s: %v", trialSelName, err)
			}
		})
	}
}

// TestBootSetSelectorRuntimeSwitch exercises both modes of the
// SPACEWAVE_OS_BOOT_SET_SELECTOR production gate across Directory and Pi 4
// layouts:
//  1. Default OFF (unset / "0"): startup, rollback, and rootfs-only updates
//     (identical /boot-set or absent /boot-set) retain prior behavior with ZERO
//     FAT mutations; any release changing /boot-set fails closed with
//     ErrBootSetSelectorDisabled in both RunStageRelease and
//     AcceptTrialWithBootSetEvidence without mutating image.s4wave or FAT.
//  2. Explicit Opt-In ("1"): changed /boot-set without a mounted bootSetDir
//     fails closed with ErrBootSetDirRequired, and with a mounted bootSetDir
//     stages into an immutable bs-<16hex> slot and promotes cleanly on verified
//     running-slot evidence.
func TestBootSetSelectorRuntimeSwitch(t *testing.T) {
	// Start an isolated Space with baseline A (v1), rootfs-only A2 (same v1)
	// and A3 (no boot-set), and changed-firmware B (v2) and B2 (v3).
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ownerPeer, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	ownerKey, err := ownerPeer.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pinned := []peer.ID{ownerPeer.GetPeerID()}

	// Build and sign all five fixture images.
	initBytes := []byte("init-switch-fixture")
	busyboxBytes := []byte("busybox-switch-fixture")
	imageA := writeOSImage(t, ctx, tb.Engine, "os/image/switch-a", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v1\n",
	})
	imageA2 := writeOSImage(t, ctx, tb.Engine, "os/image/switch-a2", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver":        "v1\n",
		"etc/spacewave-option-trace": "rootfs-same-bootset\n",
	})
	imageA3 := writeOSImage(t, ctx, tb.Engine, "os/image/switch-a3", initBytes, busyboxBytes, map[string]string{
		"etc/spacewave-option-trace": "rootfs-no-bootset\n",
	})
	imageB := writeOSImage(t, ctx, tb.Engine, "os/image/switch-b", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v2\n",
	})
	imageB2 := writeOSImage(t, ctx, tb.Engine, "os/image/switch-b2", initBytes, busyboxBytes, map[string]string{
		"boot-set/kernel.ver": "v3\n",
	})
	authA, err := os_image.SignImage(ownerKey, imageA)
	if err != nil {
		t.Fatal(err)
	}
	authA2, err := os_image.SignImage(ownerKey, imageA2)
	if err != nil {
		t.Fatal(err)
	}
	authA3, err := os_image.SignImage(ownerKey, imageA3)
	if err != nil {
		t.Fatal(err)
	}
	authB, err := os_image.SignImage(ownerKey, imageB)
	if err != nil {
		t.Fatal(err)
	}
	authB2, err := os_image.SignImage(ownerKey, imageB2)
	if err != nil {
		t.Fatal(err)
	}

	// Verify both default-off and explicit opt-in across Directory and Pi 4 layouts.
	for _, layout := range []string{"directory", "pi4"} {
		t.Run(layout, func(t *testing.T) {
			// Start with default-off mode explicitly unset.
			t.Setenv(boot.BootSetSelectorEnv, "")

			// Seed accepted A into a local image store.
			system := filepath.Join(t.TempDir(), "image")
			cs, err := tb.Engine.BuildStorageCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := boot.ExportImage(ctx, le, system, cs.GetBlockStore(), imageA); err != nil {
				cs.Release()
				t.Fatal(err)
			}
			cs.Release()
			if err := boot.AuthorizeImage(ctx, le, system, authA, imageA); err != nil {
				t.Fatal(err)
			}

			// Prepare daemon socket dir, pinned signers, and local os/system node.
			data, err := os.MkdirTemp("", "os-sw-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(data) })
			if err := os.MkdirAll(filepath.Join(data, "daemon"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os_image.WriteSigners(filepath.Join(data, "pinned-signers"), pinned); err != nil {
				t.Fatal(err)
			}
			releaseKey := "os/release/switch-" + layout
			relA2, err := os_release.NewRelease(authA2)
			if err != nil {
				t.Fatal(err)
			}
			if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relA2); err != nil {
				t.Fatal(err)
			}
			node := os_system_controller.NewController(le, tb.Bus, &os_system.Config{
				EngineId:  tb.EngineID,
				ObjectKey: releaseKey,
			})
			releaseNode, err := tb.Bus.AddController(ctx, node, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(releaseNode)
			sockPath := filepath.Join(data, "daemon", "spacewave.sock")
			lis, err := net.Listen("unix", sockPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lis.Close() })
			srv := srpc.NewServer(srpc.NewMux(os_system.NewInvoker(tb.Bus)))
			go func() {
				for {
					nc, aerr := lis.Accept()
					if aerr != nil {
						return
					}
					mc, merr := srpc.NewMuxedConn(nc, false, nil)
					if merr != nil {
						_ = nc.Close()
						continue
					}
					go func() { _ = srv.AcceptMuxedConn(ctx, mc) }()
				}
			}()

			// Populate a pre-existing FAT boot-set directory with active/ and
			// scratch dirs; default-off must leave every entry byte-for-byte intact.
			bootSetDir := filepath.Join(t.TempDir(), "boot-set")
			if err := os.MkdirAll(filepath.Join(bootSetDir, "active"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bootSetDir, "active", "kernel.ver"), []byte("v1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(bootSetDir, "stage-untouched"), 0o755); err != nil {
				t.Fatal(err)
			}
			selFile, selOrig := "active-slot", "active\n"
			if layout == "pi4" {
				selFile, selOrig = "config.txt", "arm_64bit=1\nos_prefix=active/\n"
			}
			if err := os.WriteFile(filepath.Join(bootSetDir, selFile), []byte(selOrig), 0o644); err != nil {
				t.Fatal(err)
			}
			assertFATUntouched := func(label string) {
				t.Helper()
				got, err := os.ReadFile(filepath.Join(bootSetDir, selFile))
				if err != nil || string(got) != selOrig {
					t.Fatalf("%s modified %s: got=%q want=%q err=%v", label, selFile, string(got), selOrig, err)
				}
				if _, err := os.Stat(filepath.Join(bootSetDir, "stage-untouched")); err != nil {
					t.Fatalf("%s touched stage-untouched: %v", label, err)
				}
				entries, err := os.ReadDir(bootSetDir)
				if err != nil {
					t.Fatal(err)
				}
				for _, ent := range entries {
					if strings.HasPrefix(ent.Name(), "bs-") || ent.Name() == "tryboot.txt" || ent.Name() == "trial-slot" {
						t.Fatalf("%s created unexpected boot-set entry %q while switch was OFF", label, ent.Name())
					}
				}
			}

			// Default OFF (1): Startup selects A cleanly without touching FAT.
			sel, err := boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || sel.RebootRequired || sel.TrialBootMismatch || !sel.Image.EqualVT(imageA) {
				t.Fatalf("default-off startup unexpected selection: sel=%+v err=%v", sel, err)
			}
			assertFATUntouched("default-off startup")

			// Default OFF (2): Rootfs-only update A2 (identical /boot-set) retains prior path.
			if err := boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:]); err != nil {
				t.Fatalf("default-off identical /boot-set RunStageRelease A2: %v", err)
			}
			assertFATUntouched("default-off stage A2")
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || !sel.OnTrial() || sel.TrialBootMismatch || !sel.Image.EqualVT(imageA2) {
				t.Fatalf("default-off trial A2 unexpected selection: sel=%+v err=%v", sel, err)
			}
			if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{Available: false}); err != nil {
				t.Fatalf("default-off identical /boot-set AcceptTrial A2: %v", err)
			}
			assertFATUntouched("default-off accept A2")

			// Default OFF (3): Rootfs-only update A3 (no /boot-set) retains prior path.
			relA3, err := os_release.NewRelease(authA3)
			if err != nil {
				t.Fatal(err)
			}
			if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relA3); err != nil {
				t.Fatal(err)
			}
			if err := boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:]); err != nil {
				t.Fatalf("default-off absent /boot-set RunStageRelease A3: %v", err)
			}
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || !sel.OnTrial() || !sel.Image.EqualVT(imageA3) {
				t.Fatalf("default-off trial A3 unexpected selection: sel=%+v err=%v", sel, err)
			}
			if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{Available: false}); err != nil {
				t.Fatalf("default-off absent /boot-set AcceptTrial A3: %v", err)
			}
			assertFATUntouched("default-off accept A3")

			// Default OFF (4): Release B changing /boot-set FAILS CLOSED in RunStageRelease.
			relB, err := os_release.NewRelease(authB)
			if err != nil {
				t.Fatal(err)
			}
			if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB); err != nil {
				t.Fatal(err)
			}
			if err := boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:]); !errors.Is(err, boot.ErrBootSetSelectorDisabled) {
				t.Fatalf("default-off changed /boot-set expected ErrBootSetSelectorDisabled, got %v", err)
			}
			assertFATUntouched("default-off refused stage B")
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || !sel.Image.EqualVT(imageA3) {
				t.Fatalf("default-off leaked trial after refused B: sel=%+v err=%v", sel, err)
			}

			// Default OFF (5): Even if changed-boot-set trial B was staged externally,
			// AcceptTrialWithBootSetEvidence FAILS CLOSED with ErrBootSetSelectorDisabled
			// and rollback leaves FAT untouched.
			csB, err := tb.Engine.BuildStorageCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := boot.StageRevision(ctx, le, system, csB.GetBlockStore(), authB, imageB); err != nil {
				csB.Release()
				t.Fatal(err)
			}
			csB.Release()
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || !sel.OnTrial() || !sel.Image.EqualVT(imageB) {
				t.Fatalf("default-off externally staged B select: sel=%+v err=%v", sel, err)
			}
			if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, boot.BootSlotEvidence{Available: false}); !errors.Is(err, boot.ErrBootSetSelectorDisabled) {
				t.Fatalf("default-off changed /boot-set accept expected ErrBootSetSelectorDisabled, got %v", err)
			}
			assertFATUntouched("default-off refused accept B")
			sel, err = boot.SelectRevisionWithBootSet(ctx, le, system, bootSetDir, pinned)
			if err != nil || sel.OnTrial() || !sel.Image.EqualVT(imageA3) {
				t.Fatalf("default-off rollback after refused accept B: sel=%+v err=%v", sel, err)
			}
			assertFATUntouched("default-off rollback B")

			// Explicit Opt-In (1): With SPACEWAVE_OS_BOOT_SET_SELECTOR=1, changed
			// /boot-set B2 without a bootSetDir fails closed with ErrBootSetDirRequired.
			t.Setenv(boot.BootSetSelectorEnv, "1")
			relB2, err := os_release.NewRelease(authB2)
			if err != nil {
				t.Fatal(err)
			}
			if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB2); err != nil {
				t.Fatal(err)
			}
			if err := boot.RunStageRelease(boot.StageReleaseArgs(system, data)[1:]); !errors.Is(err, boot.ErrBootSetDirRequired) {
				t.Fatalf("opt-in changed /boot-set without bootSetDir expected ErrBootSetDirRequired, got %v", err)
			}

			// Explicit Opt-In (2): With bootSetDir present, B2 stages into an
			// immutable bs-<16hex> slot and promotes cleanly on verified evidence.
			if err := boot.RunStageRelease(boot.StageReleaseArgsWithBootSet(system, data, bootSetDir)[1:]); err != nil {
				t.Fatalf("opt-in RunStageRelease B2: %v", err)
			}
			var slotB2 string
			if layout == "pi4" {
				a, err := boot.NewPi4BootSetAdapter(bootSetDir)
				if err != nil {
					t.Fatal(err)
				}
				slotB2, err = a.TrialSlot()
				if err != nil {
					t.Fatalf("opt-in Pi4 TrialSlot: %v", err)
				}
				if !boot.ShouldTrybootRebootDir(bootSetDir) {
					t.Fatal("opt-in Pi4 ShouldTrybootRebootDir must be true")
				}
			} else {
				a, err := boot.NewDirectoryBootSetAdapter(bootSetDir)
				if err != nil {
					t.Fatal(err)
				}
				slotB2, err = a.TrialSlot()
				if err != nil {
					t.Fatalf("opt-in Dir TrialSlot: %v", err)
				}
			}
			evB2 := boot.BootSlotEvidence{
				Available:       true,
				Slot:            slotB2,
				TrybootVerified: true,
				RequiresTryboot: layout == "pi4",
				Source:          "test-optin",
			}
			sel, err = boot.SelectRevisionWithBootSetEvidence(ctx, le, system, bootSetDir, pinned, evB2)
			if err != nil || !sel.OnTrial() || sel.TrialBootMismatch || !sel.Image.EqualVT(imageB2) {
				t.Fatalf("opt-in trial B2 select: sel=%+v err=%v", sel, err)
			}
			if err := boot.AcceptTrialWithBootSetEvidence(ctx, le, system, bootSetDir, sel, evB2); err != nil {
				t.Fatalf("opt-in AcceptTrial B2: %v", err)
			}
			gotVer, err := os.ReadFile(filepath.Join(bootSetDir, slotB2, "kernel.ver"))
			if err != nil || string(gotVer) != "v3\n" {
				t.Fatalf("opt-in promoted %s/kernel.ver=%q err=%v", slotB2, string(gotVer), err)
			}
			if gotLegacy, err := os.ReadFile(filepath.Join(bootSetDir, "active", "kernel.ver")); err != nil || string(gotLegacy) != "v1\n" {
				t.Fatalf("opt-in destroyed legacy active/: got=%q err=%v", string(gotLegacy), err)
			}
		})
	}
}
