package s4wave_scene_capture

import (
	"strconv"

	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
)

const (
	// InputVideo names the frames Step's input: a directory holding the room
	// video as VideoFile.
	InputVideo = "video"
	// VideoFile is the video's file name in the video input. ffmpeg reads its
	// container format from its contents, so the name carries no extension.
	VideoFile = "video"
	// OutputFrames names the frames Step's output: a directory holding the
	// decoded frames under FramesDir.
	OutputFrames = "frames"
	// FramesDir is the frames output's directory of JPEG frames, numbered in
	// time order from 00001.jpg.
	FramesDir = "images"
	// FrameSize bounds the long side of a frame in pixels. A phone's 4K video
	// would otherwise give frames too large to train on one card.
	FrameSize = 1600
)

// FramesConfig returns the Docker config of the frames Step: ffmpeg, from the
// image frames.Dockerfile builds, decodes the video input into fps frames a
// second, turned upright and scaled down to at most FrameSize pixels on the
// long side, and writes them to the frames output.
func FramesConfig(image string, fps uint32) *forge_lib_docker.Config {
	size := strconv.Itoa(FrameSize)
	scale := "fps=" + strconv.FormatUint(uint64(fps), 10) +
		",scale='min(" + size + ",iw)':'min(" + size + ",ih)':force_original_aspect_ratio=decrease"
	dir := "/outputs/" + OutputFrames + "/" + FramesDir
	return &forge_lib_docker.Config{
		Image:       image,
		NetworkMode: "none",
		MilliCpu:    2000,
		MemoryBytes: 2 << 30,
		InputMounts: map[string]string{InputVideo: "/" + InputVideo},
		OutputDir:   "/outputs",
		Outputs:     []string{OutputFrames},
		Command: []string{
			"sh", "-c", `mkdir -p "$1" && exec ffmpeg -nostdin -loglevel error -i "$2" -vf "$3" -q:v 2 "$1/%05d.jpg"`, "sh",
			dir, "/" + InputVideo + "/" + VideoFile, scale,
		},
	}
}
