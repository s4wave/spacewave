package s4wave_scene_capture

import (
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
)

const (
	// InputSplat names the convert Step's input, the train Step's output.
	InputSplat = OutputSplat
	// OutputScene names the convert Step's output: a directory holding the
	// splat as SceneFile, which a Scene's splat layer opens.
	OutputScene = "scene"
	// SceneFile is the converted splat's file name in the scene output, a
	// binary glTF whose primitive uses the KHR_gaussian_splatting extension.
	SceneFile = "splat.glb"
)

// ConvertConfig returns the Docker config of the convert Step:
// SplatTransform, from the image convert.Dockerfile builds, converts the
// trained PLY into GLB on the CPU and writes it to the scene output.
func ConvertConfig(image string) *forge_lib_docker.Config {
	dir := "/outputs/" + OutputScene
	return &forge_lib_docker.Config{
		Image:       image,
		NetworkMode: "none",
		MilliCpu:    1000,
		MemoryBytes: 4 << 30,
		Env:         map[string]string{"HOME": "/tmp"},
		InputMounts: map[string]string{InputSplat: "/" + InputSplat},
		OutputDir:   "/outputs",
		Outputs:     []string{OutputScene},
		Command: []string{
			"sh", "-c", `mkdir -p "$1" && exec splat-transform --quiet --gpu cpu "$2" "$1/$3"`, "sh",
			dir, "/" + InputSplat + "/" + SplatFile, SceneFile,
		},
	}
}
