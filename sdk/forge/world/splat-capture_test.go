//go:build linux && !tinygo

package s4wave_forge_world

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/fastjson"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	s4wave_scene_capture "github.com/s4wave/spacewave/sdk/scene/capture"
)

// Keys of the Drive holding the room file, the source object Make a splat
// stores, and the splat the capture Flowgraph stores.
const (
	splatDriveKey  = "drive/clips"
	splatSourceKey = "scene/source"
	splatSceneKey  = "scene/splat"
)

// TestSplatCaptureFromVideo runs the whole capture Flowgraph on a Device
// whose Worker offers this host's one graphics card: Make a splat stores the
// video SPACEWAVE_SPLAT_VIDEO names from a Drive, and frames, poses, train and
// tile turn it into a splat object. It kills the train Step's container
// while it trains, as a crashed trainer would, and requires the run to pause
// at train with no splat stored. The resumed run must run train alone, from
// the poses it kept, and store a tileset whose root tile is a GLB splat using
// KHR_gaussian_splatting.
//
// The frames, poses and convert images are those their Dockerfiles in
// sdk/scene/capture tag; SPACEWAVE_SPLAT_IMAGE names the train image.
func TestSplatCaptureFromVideo(t *testing.T) {
	s := readSplatTrain(t)
	video := os.Getenv("SPACEWAVE_SPLAT_VIDEO")
	if video == "" {
		t.Skip("set SPACEWAVE_SPLAT_VIDEO")
	}
	data, err := os.ReadFile(video)
	if err != nil {
		t.Fatal(err)
	}

	// Store the video in a Drive, and make a splat of it on the Device.
	f := s.startWorker(t, workerHarnessOptions{milliCpu: 6000}, "splat-capture")
	f.storeWorkerDevice(splatDeviceKey)
	f.storeTree(splatDriveKey, fstest.MapFS{"clips/room.mp4": {Data: data, Mode: 0o644}})
	images := s4wave_scene_capture.DefaultImages
	images.Train = s.image
	splat := &s4wave_scene_capture.Splat{
		Capture: s4wave_scene_capture.Capture{
			Images:          images,
			SourceKey:       splatSourceKey,
			SourceFile:      s4wave_scene_capture.VideoFile,
			SplatKey:        splatSceneKey,
			DeviceKey:       splatDeviceKey,
			FramesPerSecond: 4,
			TrainSteps:      s.steps,
			Docker: func(conf *forge_lib_docker.Config) {
				conf.DockerPath = s.dockerPath
				conf.DockerEnv = map[string]string{"PATH": os.Getenv("PATH")}
			},
		},
		DriveKey:     splatDriveKey,
		Path:         "clips/room.mp4",
		FlowgraphKey: splatGraphKey,
		RunKey:       splatRunKey,
		ClusterKey:   harnessClusterKey,
	}
	started := time.Now()
	f.transact(func(ctx context.Context, ws world.WorldState) error {
		return splat.Start(ctx, ws, f.sender)
	})
	f.attachRun(splatRunKey)

	// The video object names the Drive file's own node: no bytes copied.
	if video := f.readTreeFile(f.objectRoot(splatSourceKey), s4wave_scene_capture.VideoFile); !bytes.Equal(video, data) {
		t.Fatalf("video object holds %d bytes, want the Drive file's %d", len(video), len(data))
	}

	// Run frames and poses, and kill the trainer once it holds the card.
	f.waitTask(splatRunKey, s4wave_scene_capture.NodePoses, true)
	t.Logf("frames and poses took %s", time.Since(started).Round(time.Second))
	f.waitTask(splatRunKey, s4wave_scene_capture.NodeTrain, false)
	f.waitCards("the card reserved", s.cards[0].GetId())
	trainer := s.runningContainer(t)
	if out, err := exec.CommandContext(f.ctx, s.dockerPath, "kill", trainer).CombinedOutput(); err != nil {
		t.Fatalf("docker kill %s: %v: %s", trainer, err, out)
	}
	t.Logf("killed trainer %s", trainer)

	// The run pauses at train, stores no splat and returns the card.
	f.wait("the run paused at train", func() bool {
		run := f.readRun(splatRunKey)
		return run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
	})
	if run := f.readRun(splatRunKey); run.GetPausedNode() != s4wave_scene_capture.NodeTrain {
		t.Fatalf("run paused at %q (%s), want train", run.GetPausedNode(), run.GetPauseReason())
	}
	obj, found, err := f.tb.WorldState.GetObject(f.ctx, splatSceneKey)
	world.ReleaseObjectState(obj)
	if err != nil || found {
		t.Fatalf("splat object after the failed train: found=%v err=%v", found, err)
	}
	f.waitCards("the card released after the kill")

	// Resume: train runs again from the kept poses, then convert stores the
	// splat, and frames and poses do not run again.
	f.transact(func(ctx context.Context, ws world.WorldState) error {
		return flowgraph_run.ResumeRun(ctx, ws, splatRunKey)
	})
	var run *s4wave_flowgraph.FlowgraphRun
	f.wait("the resumed run complete", func() bool {
		run = f.readRun(splatRunKey)
		if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED {
			t.Fatalf("resumed run paused at %s: %s", run.GetPausedNode(), run.GetPauseReason())
		}
		return run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE
	})
	t.Logf("capture took %s", time.Since(started).Round(time.Second))
	// ResumeRun resets the paused Step's visits, so train counts its rerun
	// alone.
	want := map[string]uint32{
		s4wave_scene_capture.NodeFrames: 1, s4wave_scene_capture.NodePoses: 1,
		s4wave_scene_capture.NodeTrain: 1, s4wave_scene_capture.NodeTile: 1,
	}
	for node, count := range want {
		if got := run.GetVisits()[node].GetCount(); got != count {
			t.Errorf("%s ran %d times, want %d", node, got, count)
		}
	}
	f.waitCards("the card released")

	f.requireTileset(splatSceneKey)
}

// TestSplatImportFromFile runs the capture Flowgraph on a splat file
// SPACEWAVE_SPLAT_FILE names, such as an SPZ, on a Device whose Worker
// offers no graphics card: Make a splat stores the file from a Drive, and
// the tile Step alone converts it with SplatTransform and tiles it. The run
// must complete with tile run once and store a tileset whose root tile is a
// GLB splat using KHR_gaussian_splatting. The tile image is the one
// sdk/scene/capture/tile.Dockerfile tags.
func TestSplatImportFromFile(t *testing.T) {
	file := os.Getenv("SPACEWAVE_SPLAT_FILE")
	if file == "" {
		t.Skip("set SPACEWAVE_SPLAT_FILE")
	}
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		t.Skip(err.Error())
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	// Store the file in a Drive, and make a splat of it on a Device with no
	// card.
	s := &splatTrain{dockerPath: dockerPath}
	f := s.startWorker(t, workerHarnessOptions{milliCpu: 2000}, "splat-import")
	f.storeWorkerDevice(splatDeviceKey)
	name := "scans/room" + filepath.Ext(file)
	f.storeTree(splatDriveKey, fstest.MapFS{name: {Data: data, Mode: 0o644}})
	splat := &s4wave_scene_capture.Splat{
		Capture: s4wave_scene_capture.Capture{
			Images:     s4wave_scene_capture.DefaultImages,
			SourceKey:  splatSourceKey,
			SourceFile: s4wave_scene_capture.SourceFile(name),
			SplatKey:   splatSceneKey,
			DeviceKey:  splatDeviceKey,
			Docker: func(conf *forge_lib_docker.Config) {
				conf.DockerPath = s.dockerPath
				conf.DockerEnv = map[string]string{"PATH": os.Getenv("PATH")}
			},
		},
		DriveKey:     splatDriveKey,
		Path:         name,
		FlowgraphKey: splatGraphKey,
		RunKey:       splatRunKey,
		ClusterKey:   harnessClusterKey,
	}
	started := time.Now()
	f.transact(func(ctx context.Context, ws world.WorldState) error {
		return splat.Start(ctx, ws, f.sender)
	})
	f.attachRun(splatRunKey)

	// The run completes after the tile Step alone.
	var run *s4wave_flowgraph.FlowgraphRun
	f.wait("the import run complete", func() bool {
		run = f.readRun(splatRunKey)
		if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED {
			t.Fatalf("import run paused at %s: %s", run.GetPausedNode(), run.GetPauseReason())
		}
		return run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE
	})
	t.Logf("import took %s", time.Since(started).Round(time.Second))
	if visits := run.GetVisits(); len(visits) != 1 || visits[s4wave_scene_capture.NodeTile].GetCount() != 1 {
		t.Fatalf("import ran %v, want tile once", visits)
	}
	f.requireTileset(splatSceneKey)
}

// requireTileset requires the object key to be a UnixFS directory holding a
// tileset, whose root tile is a splat GLB beside it.
func (f *flowgraphFixture) requireTileset(key string) {
	t := f.t
	if typeID, err := world_types.GetObjectType(f.ctx, f.tb.WorldState, key); err != nil || typeID != unixfs_world.FSNodeTypeID {
		t.Fatalf("splat object type %q err=%v, want %s", typeID, err, unixfs_world.FSNodeTypeID)
	}
	root := f.objectRoot(key)
	tileset, err := fastjson.ParseBytes(f.readTreeFile(root, s4wave_scene_capture.SceneFile))
	if err != nil {
		t.Fatalf("read the tileset: %v", err)
	}
	uri := string(tileset.GetStringBytes("root", "content", "uri"))
	if uri == "" {
		t.Fatal("the tileset's root tile has no content")
	}
	glb := f.readTreeFile(root, uri)
	gltf := glbJSON(t, glb)
	if !strings.Contains(gltf, `"KHR_gaussian_splatting"`) {
		t.Fatalf("splat GLB's glTF names no KHR_gaussian_splatting: %.400s", gltf)
	}
	t.Logf("stored a tileset whose %d byte root tile is %s", len(glb), uri)
}

// runningContainer waits for the one running container of the train image.
// The Worker reserves the card before it starts the container, and Docker
// changes no World state, so it checks each second.
func (s *splatTrain) runningContainer(t *testing.T) string {
	for {
		// List the image's running containers.
		out, err := exec.CommandContext(t.Context(), s.dockerPath, "ps", "--quiet", "--filter", "ancestor="+s.image).Output()
		if err != nil {
			t.Fatal(err)
		}
		switch ids := strings.Fields(string(out)); len(ids) {
		case 0:
		case 1:
			return ids[0]
		default:
			t.Fatalf("%d running %s containers, want 1", len(ids), s.image)
		}

		// Wait a second before looking again.
		select {
		case <-t.Context().Done():
			t.Fatal("no running train container")
		case <-time.After(time.Second):
		}
	}
}

// glbJSON returns the JSON chunk of a binary glTF: a 12 byte header with the
// magic "glTF", then a chunk whose 8 byte header gives its length and type.
func glbJSON(t *testing.T, glb []byte) string {
	if len(glb) < 20 || !bytes.Equal(glb[:4], []byte("glTF")) {
		t.Fatalf("splat is not a binary glTF: %d bytes", len(glb))
	}
	n := binary.LittleEndian.Uint32(glb[12:16])
	if string(glb[16:20]) != "JSON" || uint64(n) > uint64(len(glb)-20) {
		t.Fatal("binary glTF does not start with a JSON chunk")
	}
	return string(glb[20 : 20+n])
}
