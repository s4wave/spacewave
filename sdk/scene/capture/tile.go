package s4wave_scene_capture

import (
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
)

const (
	// InputSplat names the tile Step's input, the train Step's output.
	InputSplat = OutputSplat
	// OutputScene names the tile Step's output: a directory holding the
	// splat's tileset as SceneFile and its tiles below it, which a Scene's
	// splat layer opens.
	OutputScene = "scene"
	// SceneFile is the tileset's file name in the scene output: 3D Tiles 1.1
	// whose tiles are binary glTF using the KHR_gaussian_splatting extension,
	// each parent a simplified level of detail of its children.
	SceneFile = "tileset.json"
)

// tileMemory is the tile Step's container memory. The converter plans its
// working set to the budget below it and spills the rest to /tmp, so a splat
// of any size tiles in this much.
const tileMemory = 4 << 30

// TileConfig returns the Docker config of the tile Step:
// 3DGS-PLY-3DTiles-Converter, from the image tile.Dockerfile builds, turns
// the trained PLY into a tileset on the CPU and writes it to the scene
// output, so a viewer streams the splat by level of detail and reads only
// the tiles in view.
func TileConfig(image string) *forge_lib_docker.Config {
	return &forge_lib_docker.Config{
		Image:       image,
		NetworkMode: "none",
		MilliCpu:    2000,
		MemoryBytes: tileMemory,
		Env:         map[string]string{"HOME": "/tmp"},
		InputMounts: map[string]string{InputSplat: "/" + InputSplat},
		OutputDir:   "/outputs",
		Outputs:     []string{OutputScene},
		// The converter writes SceneFile in the directory it is given and
		// keeps its working files in /tmp, out of the output.
		Command: []string{
			"3dgs-ply-3dtiles-converter", "--no-open-inspector", "--memory-budget", "3", "--tmp-dir", "/tmp",
			"/" + InputSplat + "/" + SplatFile, "/outputs/" + OutputScene,
		},
	}
}
