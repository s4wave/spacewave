package s4wave_scene_capture_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	cluster_controller "github.com/s4wave/spacewave/forge/cluster/controller"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_scene_capture "github.com/s4wave/spacewave/sdk/scene/capture"
)

// TestGenerateScanStepLoadsInScene runs the native capture-to-scan Flowgraph
// Step end to end on a real Forge Worker, verifies the generated 3D Tiles
// Gaussian splat scan (tileset.json and tiles/0.glb with KHR_gaussian_splatting)
// is committed to the World object sink, and loads it cleanly into a Scene
// SplatLayer.
func TestGenerateScanStepLoadsInScene(t *testing.T) {
	// Start a Forge testbed with the capture-to-scan Step, Flowgraph run
	// controller, and Scene World operations.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	tb, err := testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	s4wave_scene_capture.AddFactories(tb.Bus, tb.StaticResolver)
	tb.StaticResolver.AddFactory(flowgraph_run.NewFactory(tb.Bus))

	// Register Forge and Scene World operations on the testbed engine.
	forgeOps := world.NewLookupOpController("forge-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp)
	releaseForgeOps, err := tb.Bus.AddController(ctx, forgeOps, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseForgeOps)
	sceneOps := world.NewLookupOpController("scene-ops", tb.EngineID, world.NewSchema(s4wave_scene.SceneTypes).LookupOp)
	releaseSceneOps, err := tb.Bus.AddController(ctx, sceneOps, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseSceneOps)

	// Start a Cluster and Worker peer to execute the Flowgraph Step.
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	workerPeerID := workerPeer.GetPeerID()
	keypair, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, workerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releasePeer)

	const (
		clusterKey = "cluster/scan"
		workerKey  = "worker/scan"
		captureKey = "scene/lab/capture"
		scanKey    = "scene/lab/splat"
		graphKey   = "flowgraph/lab-scan"
		runKey     = "flowgraph-run/lab-scan"
		sceneKey   = "scene/lab"
	)
	sender := tb.Volume.GetPeerID()
	ws := tb.WorldState
	if _, _, err := forge_cluster.CreateCluster(ctx, ws, clusterKey, "scan-cluster", workerPeerID, sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, ws, workerKey, "scan-worker", []*identity.Keypair{keypair}, sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, ws, clusterKey, workerKey, sender); err != nil {
		t.Fatal(err)
	}
	_, clusterRef, err := cluster_controller.StartControllerWithConfig(ctx, tb.Bus, cluster_controller.NewConfig(tb.EngineID, clusterKey, workerPeerID))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clusterRef.Release)
	_, workerRef, err := worker_controller.StartControllerWithConfig(ctx, tb.Bus, worker_controller.NewConfig(tb.EngineID, workerKey, workerPeerID, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workerRef.Release)

	// Store the deterministic sample PLY capture in a UnixFS World object.
	storeUnixFSTree(t, ctx, tb, captureKey, fstest.MapFS{
		s4wave_scene_capture.DefaultCaptureFile: {Data: s4wave_scene_capture.SampleCapturePLY(), Mode: 0o644},
	})

	// Create the capture-to-scan Flowgraph and start its run.
	update, err := s4wave_scene_capture.GenerateScanGraph(captureKey, s4wave_scene_capture.DefaultCaptureFile, scanKey, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		createOp := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "Generate scan"}
		if _, err := createOp.ApplyWorldOp(ctx, nil, tx, sender); err != nil {
			return err
		}
		if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, graphKey, update); err != nil {
			return err
		}
		return flowgraph_run.StartRun(ctx, tx, sender, runKey, graphKey, clusterKey, nil)
	}); err != nil {
		t.Fatal(err)
	}
	_, runRef, err := flowgraph_run.StartControllerWithConfig(ctx, tb.Bus, flowgraph_run.NewConfig(tb.EngineID, runKey))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runRef.Release)

	// Wait for the Flowgraph run to finish and commit the scan object.
	run := waitForRunTerminal(t, ctx, tb, runKey)
	if run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE {
		t.Fatalf("run state = %s (paused at %q: %s), want COMPLETE", run.GetState(), run.GetPausedNode(), run.GetPauseReason())
	}

	// Verify the committed scan object is a UnixFS directory with a valid 3D
	// Tiles tileset and KHR_gaussian_splatting GLB tile.
	typeID, err := world_types.GetObjectType(ctx, ws, scanKey)
	if err != nil || typeID != unixfs_world.FSNodeTypeID {
		t.Fatalf("scan object type = %q err=%v, want %s", typeID, err, unixfs_world.FSNodeTypeID)
	}
	tilesetBytes := readUnixFSFile(t, ctx, tb, scanKey, s4wave_scene_capture.SceneFile)
	tileset, err := fastjson.ParseBytes(tilesetBytes)
	if err != nil {
		t.Fatalf("parse tileset: %v", err)
	}
	if got := string(tileset.GetStringBytes("asset", "version")); got != "1.1" {
		t.Fatalf("tileset asset version = %q, want 1.1", got)
	}
	tileURI := string(tileset.GetStringBytes("root", "content", "uri"))
	if tileURI != s4wave_scene_capture.ScanTileFile {
		t.Fatalf("tileset root uri = %q, want %q", tileURI, s4wave_scene_capture.ScanTileFile)
	}
	boxVals := tileset.GetArray("root", "boundingVolume", "box")
	if len(boxVals) != 12 {
		t.Fatalf("tileset bounding box len = %d, want 12", len(boxVals))
	}
	hx, hy, hz := boxVals[3].GetFloat64(), boxVals[7].GetFloat64(), boxVals[11].GetFloat64()
	if math.Abs(hx-2.0) > 1e-5 || math.Abs(hy-1.2) > 1e-5 || math.Abs(hz-2.0) > 1e-5 {
		t.Fatalf("tileset bounding box half-extents = (%v, %v, %v), want (2, 1.2, 2)", hx, hy, hz)
	}

	tileGLB := readUnixFSFile(t, ctx, tb, scanKey, tileURI)
	gltfJSON, binLen := parseGLBChunks(t, tileGLB)
	if !strings.Contains(gltfJSON, `"KHR_gaussian_splatting"`) {
		t.Fatalf("GLB JSON missing KHR_gaussian_splatting: %.300s", gltfJSON)
	}
	for _, attr := range []string{
		`"POSITION"`,
		`"KHR_gaussian_splatting:ROTATION"`,
		`"KHR_gaussian_splatting:SCALE"`,
		`"KHR_gaussian_splatting:OPACITY"`,
		`"KHR_gaussian_splatting:SH_DEGREE_0_COEF_0"`,
	} {
		if !strings.Contains(gltfJSON, attr) {
			t.Fatalf("GLB JSON missing attribute %s", attr)
		}
	}
	// 8 Gaussians * (3+4+3+1+3) float32s * 4 bytes = 448 bytes.
	if binLen != 8*14*4 {
		t.Fatalf("GLB BIN chunk length = %d, want %d", binLen, 8*14*4)
	}

	// Create a Scene and load the generated scan into its splat layer.
	if _, _, err := ws.ApplyWorldOp(ctx, &s4wave_scene.CreateSceneOp{
		ObjectKey: sceneKey,
		Name:      "Lab",
		Timestamp: timestamppb.Now(),
	}, sender); err != nil {
		t.Fatalf("create scene: %v", err)
	}
	if _, _, err := ws.ApplyWorldOp(ctx, &s4wave_scene.PutSceneLayerOp{
		ObjectKey: sceneKey,
		Layer: &s4wave_scene.SceneLayer{
			Id: "splat",
			Body: &s4wave_scene.SceneLayer_Splat{Splat: &s4wave_scene.SplatLayer{
				ObjectKey: scanKey,
				Path:      s4wave_scene_capture.SceneFile,
			}},
		},
	}, sender); err != nil {
		t.Fatalf("put splat layer: %v", err)
	}

	// Read back the Scene and verify its splat layer resolves to the generated scan.
	sceneObj, err := world.MustGetObject(ctx, ws, sceneKey)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(sceneObj)
	var scene *s4wave_scene.Scene
	if _, _, err := world.AccessObjectState(ctx, sceneObj, false, func(bcs *block.Cursor) error {
		var uerr error
		scene, uerr = s4wave_scene.UnmarshalScene(ctx, bcs)
		return uerr
	}); err != nil {
		t.Fatal(err)
	}
	if err := scene.Validate(); err != nil {
		t.Fatalf("scene validate: %v", err)
	}
	if len(scene.GetLayers()) != 1 {
		t.Fatalf("scene layers = %d, want 1", len(scene.GetLayers()))
	}
	splatLayer := scene.GetLayers()[0].GetSplat()
	if splatLayer.GetObjectKey() != scanKey || splatLayer.GetPath() != s4wave_scene_capture.SceneFile {
		t.Fatalf("splat layer = %v, want %s/%s", splatLayer, scanKey, s4wave_scene_capture.SceneFile)
	}
	loadedTileset := readUnixFSFile(t, ctx, tb, splatLayer.GetObjectKey(), splatLayer.GetPath())
	if !bytes.Equal(loadedTileset, tilesetBytes) {
		t.Fatal("Scene splat layer tileset bytes differed from generated scan")
	}
}

// TestGenerateScanDeterminismAndValidation verifies byte-identical output for
// identical captures, RGB color fallback parsing, and strict rejection of
// malformed captures.
func TestGenerateScanDeterminismAndValidation(t *testing.T) {
	// Verify running BuildScanFiles twice yields byte-identical tileset and GLB.
	sample := s4wave_scene_capture.SampleCapturePLY()
	ts1, glb1, err := s4wave_scene_capture.BuildScanFiles(sample)
	if err != nil {
		t.Fatal(err)
	}
	ts2, glb2, err := s4wave_scene_capture.BuildScanFiles(sample)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ts1, ts2) || !bytes.Equal(glb1, glb2) {
		t.Fatal("BuildScanFiles output was not deterministic")
	}

	// Verify minimal point-cloud PLY with RGB colors parses with defaults.
	minimalPLY := []byte("ply\nformat ascii 1.0\nelement vertex 2\nproperty float x\nproperty float y\nproperty float z\nproperty uchar red\nproperty uchar green\nproperty uchar blue\nend_header\n0 0 0 255 128 0\n1 2 3 0 255 255\n")
	gaussians, err := s4wave_scene_capture.ParseCapturePLY(bytes.NewReader(minimalPLY))
	if err != nil {
		t.Fatalf("parse minimal RGB PLY: %v", err)
	}
	if len(gaussians) != 2 || gaussians[0].Opacity != 1 || gaussians[0].Color[0] != 1 {
		t.Fatalf("parsed minimal gaussians = %+v", gaussians)
	}

	// Reject malformed PLY captures cleanly.
	badInputs := map[string]string{
		"empty":          "",
		"not ply":        "hello world\n",
		"binary format":  "ply\nformat binary_little_endian 1.0\nelement vertex 1\nproperty float x\nproperty float y\nproperty float z\nend_header\n",
		"zero vertices":  "ply\nformat ascii 1.0\nelement vertex 0\nproperty float x\nproperty float y\nproperty float z\nend_header\n",
		"missing z":      "ply\nformat ascii 1.0\nelement vertex 1\nproperty float x\nproperty float y\nend_header\n1 2\n",
		"nan coordinate": "ply\nformat ascii 1.0\nelement vertex 1\nproperty float x\nproperty float y\nproperty float z\nend_header\nNaN 0 0\n",
		"scale overflow": "ply\nformat ascii 1.0\nelement vertex 1\nproperty float x\nproperty float y\nproperty float z\nproperty float scale_0\nproperty float scale_1\nproperty float scale_2\nend_header\n0 0 0 1e39 0 0\n",
		"truncated rows": "ply\nformat ascii 1.0\nelement vertex 2\nproperty float x\nproperty float y\nproperty float z\nend_header\n1 2 3\n",
	}
	for name, body := range badInputs {
		if _, _, err := s4wave_scene_capture.BuildScanFiles([]byte(body)); err == nil {
			t.Fatalf("%s: expected error, got nil", name)
		}
	}

	// Reject invalid GenerateScanConfig paths.
	badConf := &s4wave_scene_capture.GenerateScanConfig{SourcePath: "../escape.ply"}
	if err := badConf.Validate(); err == nil {
		t.Fatal("Validate accepted parent-traversing source_path")
	}
}

// storeUnixFSTree writes src as a UnixFS World object at key.
func storeUnixFSTree(t *testing.T, ctx context.Context, tb *testbed.Testbed, key string, src fstest.MapFS) {
	t.Helper()
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		var root *block.BlockRef
		if err := ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
			btx, bcs := cs.BuildTransactionAtRef(nil, nil)
			if err := unixfs_block.CreateFromFS(ctx, bcs, src, timestamppb.Now()); err != nil {
				return err
			}
			var err error
			root, _, err = btx.Write(ctx, true)
			return err
		}); err != nil {
			return err
		}
		obj, err := ws.CreateObject(ctx, key, &bucket.ObjectRef{RootRef: root})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, key, unixfs_world.FSNodeTypeID)
	}); err != nil {
		t.Fatalf("store unixfs %s: %v", key, err)
	}
}

// readUnixFSFile reads filePath from the UnixFS World object at key.
func readUnixFSFile(t *testing.T, ctx context.Context, tb *testbed.Testbed, key, filePath string) []byte {
	t.Helper()
	obj, err := world.MustGetObject(ctx, tb.WorldState, key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	defer world.ReleaseObjectState(obj)
	rootRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatalf("root ref %s: %v", key, err)
	}
	var data []byte
	if err := tb.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		rootCs := cs.Clone()
		rootCs.SetRootRef(rootRef.GetRootRef())
		fs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, rootCs, nil)
		h, err := unixfs.NewFSHandle(fs)
		if err != nil {
			fs.Release()
			return err
		}
		defer h.Release()
		fh, _, err := h.LookupPath(ctx, filePath)
		if fh != nil {
			defer fh.Release()
		}
		if err != nil {
			return err
		}
		sz, err := fh.GetSize(ctx)
		if err != nil {
			return err
		}
		buf := make([]byte, int(sz)) //nolint:gosec
		n, err := fh.ReadAt(ctx, 0, buf)
		if err != nil {
			return err
		}
		data = buf[:n]
		return nil
	}); err != nil {
		t.Fatalf("read %s/%s: %v", key, filePath, err)
	}
	return data
}

// waitForRunTerminal watches runKey until it reaches a terminal or paused
// state.
func waitForRunTerminal(t *testing.T, ctx context.Context, tb *testbed.Testbed, runKey string) *s4wave_flowgraph.FlowgraphRun {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		var run *s4wave_flowgraph.FlowgraphRun
		obj, found, err := tb.WorldState.GetObject(ctx, runKey)
		if err != nil {
			t.Fatalf("get run %s: %v", runKey, err)
		}
		if found {
			_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
				var uerr error
				run, uerr = block.UnmarshalBlock[s4wave_flowgraph.FlowgraphRun](ctx, bcs)
				return uerr
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				t.Fatalf("decode run %s: %v", runKey, err)
			}
			switch run.GetState() {
			case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE,
				s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED,
				s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED:
				return run
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for run %s (last state %v)", runKey, run.GetState())
		case <-ticker.C:
		}
	}
}

// parseGLBChunks validates a binary glTF 2.0 header and returns its JSON
// chunk text and BIN chunk byte length.
func parseGLBChunks(t *testing.T, glb []byte) (string, int) {
	t.Helper()
	if len(glb) < 28 || string(glb[:4]) != "glTF" {
		t.Fatalf("invalid GLB header (%d bytes)", len(glb))
	}
	version := binary.LittleEndian.Uint32(glb[4:8])
	totalLen := binary.LittleEndian.Uint32(glb[8:12])
	if version != 2 || int(totalLen) != len(glb) {
		t.Fatalf("GLB version=%d totalLen=%d actual=%d", version, totalLen, len(glb))
	}
	jsonLen := binary.LittleEndian.Uint32(glb[12:16])
	if string(glb[16:20]) != "JSON" || 20+int(jsonLen)+8 > len(glb) {
		t.Fatalf("invalid GLB JSON chunk (len=%d)", jsonLen)
	}
	jsonText := string(glb[20 : 20+jsonLen])
	if _, err := fastjson.Parse(jsonText); err != nil {
		t.Fatalf("GLB JSON chunk is not valid JSON: %v", err)
	}
	binStart := 20 + int(jsonLen)
	binLen := binary.LittleEndian.Uint32(glb[binStart : binStart+4])
	if string(glb[binStart+4:binStart+8]) != "BIN\x00" || binStart+8+int(binLen) != len(glb) {
		t.Fatalf("invalid GLB BIN chunk (len=%d)", binLen)
	}
	return jsonText, int(binLen)
}
