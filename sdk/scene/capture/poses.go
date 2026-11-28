package s4wave_scene_capture

import (
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
)

// InputFrames names the poses Step's input, the frames Step's output.
const InputFrames = OutputFrames

// posesScript finds the frames' camera poses with COLMAP and writes the
// dataset the train Step reads. The frames come from one video, so they share
// one camera and each is matched against its neighbors in time order. The
// mapper can split the frames into several models when it loses track; the
// script keeps the model with the most images, then undistorts its frames to
// pinhole cameras, which every trainer reads.
const posesScript = `set -eu
frames=/` + InputFrames + `/` + FramesDir + `
out=/outputs/` + InputPoses + `
db=/tmp/colmap.db
models=/tmp/models
mkdir -p "$models"
colmap feature_extractor --database_path "$db" --image_path "$frames" \
  --ImageReader.single_camera 1 --ImageReader.camera_model OPENCV --SiftExtraction.use_gpu 0
colmap sequential_matcher --database_path "$db" --SiftMatching.use_gpu 0
colmap mapper --database_path "$db" --image_path "$frames" --output_path "$models"
best=$(ls -S "$models"/*/images.bin 2>/dev/null | head -n 1)
if [ -z "$best" ]; then
  echo "COLMAP posed none of the frames" >&2
  exit 1
fi
colmap image_undistorter --image_path "$frames" --input_path "${best%/images.bin}" \
  --output_path "$out" --output_type COLMAP
mkdir "$out/sparse/0"
mv "$out"/sparse/*.bin "$out/sparse/0/"
rm -rf "$out/stereo" "$out"/run-colmap-*.sh
`

// PosesConfig returns the Docker config of the poses Step: COLMAP, from the
// image poses.Dockerfile builds, poses the frames input on the CPU and writes
// the COLMAP dataset the train Step reads to the poses output: the
// undistorted frames under images and their cameras under sparse/0.
func PosesConfig(image string) *forge_lib_docker.Config {
	return &forge_lib_docker.Config{
		Image:       image,
		NetworkMode: "none",
		MilliCpu:    4000,
		MemoryBytes: 6 << 30,
		Env:         map[string]string{"HOME": "/tmp", "QT_QPA_PLATFORM": "offscreen"},
		InputMounts: map[string]string{InputFrames: "/" + InputFrames},
		OutputDir:   "/outputs",
		Outputs:     []string{InputPoses},
		Command:     []string{"sh", "-c", posesScript},
	}
}
