package s4wave_scene_capture

import (
	"path"
	"slices"
	"strings"
)

// SplatFormats are the extensions of the splat files Make a splat tiles
// without training, each a format SplatTransform reads: PLY, including
// PlayCanvas's compressed PLY, Niantic's SPZ, antimatter15's splat,
// mkkellogg's ksplat and PlayCanvas's bundled SOG. The app's
// app/scene/source-kind.ts lists the same extensions.
var SplatFormats = []string{".ply", ".spz", ".splat", ".ksplat", ".sog"}

// sourceSplat is the base name of a splat file in the source object.
const sourceSplat = "source"

// SourceFile returns the name the source object gives the Drive file at p:
// a splat file is "source" with its lowercased extension, such as
// "source.spz", and any other file is a video, VideoFile.
func SourceFile(p string) string {
	ext := strings.ToLower(path.Ext(p))
	if slices.Contains(SplatFormats, ext) {
		return sourceSplat + ext
	}
	return VideoFile
}
