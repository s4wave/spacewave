package s4wave_scene_capture

import (
	"slices"

	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
)

const (
	// InputSplat names the tile Step's input: the train Step's output, or
	// the source object of a splat file.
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
// the splat file named file in the splat input into a tileset on the CPU and
// writes it to the scene output, so a viewer streams the splat by level of
// detail and reads only the tiles in view. The train Step's SplatFile is a
// standard PLY and tiles as it is; any other file, such as a person's SPZ
// or compressed PLY, is first rewritten as a standard PLY in /tmp by
// SplatTransform, which reads every format in SplatFormats.
func TileConfig(image, file string) *forge_lib_docker.Config {
	// Tile a standard PLY as it is.
	tiler := []string{"3dgs-ply-3dtiles-converter", "--no-open-inspector", "--memory-budget", "3", "--tmp-dir", "/tmp"}
	in, out := "/"+InputSplat+"/"+file, "/outputs/"+OutputScene
	command := append(slices.Clone(tiler), in, out)

	// Convert any other file to a PLY in /tmp first. The shell gets the
	// paths as arguments, so no file name is parsed as script.
	if file != SplatFile {
		const convert = `splat-transform "$0" /tmp/splat.ply && exec "$@"`
		command = append([]string{"sh", "-c", convert, in}, append(tiler, "/tmp/splat.ply", out)...)
	}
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
		Command: command,
	}
}
