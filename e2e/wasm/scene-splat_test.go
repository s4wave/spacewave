//go:build !skip_e2e && !js

package wasm

import (
	"encoding/binary"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

// sceneRoomSplat returns the room splat GLB the Scene tests draw: the file
// SPACEWAVE_SCENE_SPLAT names, such as a trained room, or else the fixture
// sceneFixtureSplat builds, so the tests run where no trained splat is.
func sceneRoomSplat(t *testing.T) []byte {
	t.Helper()
	splatPath := os.Getenv("SPACEWAVE_SCENE_SPLAT")
	if splatPath == "" {
		return sceneFixtureSplat()
	}
	splat, err := os.ReadFile(splatPath)
	if err != nil {
		t.Fatal(err)
	}
	return splat
}

// Fixture room size in meters: x and z span [-fixtureHalf, fixtureHalf] and y
// spans [0, fixtureHeight], with one Gaussian every fixtureStep on each wall.
const (
	fixtureHalf   = 2.0
	fixtureHeight = 2.5
	fixtureStep   = 1.0 / 6
)

// sceneFixtureSplat builds a splat GLB of a 4 m by 2.5 m by 4 m room whose
// floor, ceiling and four walls are grids of opaque Gaussians, each tinted
// by its wall and checkered by its cell so any camera move changes the
// view. It uses KHR_gaussian_splatting's uncompressed attributes: POSITION,
// ROTATION, SCALE and COLOR_0 as float32, with opacity in COLOR_0's alpha.
// The result is about 160 kB.
func sceneFixtureSplat() []byte {
	// Lay each wall's grid out as (origin, u axis, v axis, cells, tint).
	type wall struct {
		origin, u, v [3]float64
		nu, nv       int
		tint         [3]float64
	}
	side := int(2 * fixtureHalf / fixtureStep)
	up := int(fixtureHeight / fixtureStep)
	walls := []wall{
		{[3]float64{-fixtureHalf, 0, -fixtureHalf}, [3]float64{1, 0, 0}, [3]float64{0, 0, 1}, side, side, [3]float64{0.55, 0.45, 0.35}},
		{[3]float64{-fixtureHalf, fixtureHeight, -fixtureHalf}, [3]float64{1, 0, 0}, [3]float64{0, 0, 1}, side, side, [3]float64{0.9, 0.9, 0.85}},
		{[3]float64{-fixtureHalf, 0, -fixtureHalf}, [3]float64{1, 0, 0}, [3]float64{0, 1, 0}, side, up, [3]float64{0.8, 0.3, 0.3}},
		{[3]float64{-fixtureHalf, 0, fixtureHalf}, [3]float64{1, 0, 0}, [3]float64{0, 1, 0}, side, up, [3]float64{0.3, 0.7, 0.35}},
		{[3]float64{-fixtureHalf, 0, -fixtureHalf}, [3]float64{0, 0, 1}, [3]float64{0, 1, 0}, side, up, [3]float64{0.3, 0.4, 0.85}},
		{[3]float64{fixtureHalf, 0, -fixtureHalf}, [3]float64{0, 0, 1}, [3]float64{0, 1, 0}, side, up, [3]float64{0.85, 0.75, 0.3}},
	}

	// Write the four attributes as consecutive float32 runs.
	var position, rotation, scale, color []float32
	for _, w := range walls {
		for i := range w.nu {
			for j := range w.nv {
				for k := range 3 {
					at := w.origin[k] + (float64(i)+0.5)*fixtureStep*w.u[k] + (float64(j)+0.5)*fixtureStep*w.v[k]
					position = append(position, float32(at))
				}
				rotation = append(rotation, 0, 0, 0, 1)
				scale = append(scale, fixtureStep*0.4, fixtureStep*0.4, fixtureStep*0.4)
				shade := 1.0
				if (i+j)%2 == 1 {
					shade = 0.6
				}
				color = append(color, float32(w.tint[0]*shade), float32(w.tint[1]*shade), float32(w.tint[2]*shade), 0.95)
			}
		}
	}
	count := len(position) / 3

	// Pack the runs into the binary chunk, one buffer view each.
	var bin []byte
	views := make([]string, 0, 4)
	for _, run := range [][]float32{position, rotation, scale, color} {
		views = append(views, `{"buffer":0,"byteOffset":`+strconv.Itoa(len(bin))+`,"byteLength":`+strconv.Itoa(4*len(run))+`}`)
		for _, f := range run {
			bin = binary.LittleEndian.AppendUint32(bin, math.Float32bits(f))
		}
	}

	// Describe the Gaussians as one POINTS primitive. glTF requires
	// POSITION's bounds.
	n := strconv.Itoa(count)
	h := strconv.FormatFloat(fixtureHalf, 'g', -1, 64)
	top := strconv.FormatFloat(fixtureHeight, 'g', -1, 64)
	doc := `{"asset":{"version":"2.0"},"extensionsUsed":["KHR_gaussian_splatting"],` +
		`"buffers":[{"byteLength":` + strconv.Itoa(len(bin)) + `}],` +
		`"bufferViews":[` + strings.Join(views, ",") + `],` +
		`"accessors":[` +
		`{"bufferView":0,"componentType":5126,"count":` + n + `,"type":"VEC3","min":[-` + h + `,0,-` + h + `],"max":[` + h + `,` + top + `,` + h + `]},` +
		`{"bufferView":1,"componentType":5126,"count":` + n + `,"type":"VEC4"},` +
		`{"bufferView":2,"componentType":5126,"count":` + n + `,"type":"VEC3"},` +
		`{"bufferView":3,"componentType":5126,"count":` + n + `,"type":"VEC4"}],` +
		`"meshes":[{"primitives":[{"mode":0,"attributes":{"POSITION":0,` +
		`"KHR_gaussian_splatting:ROTATION":1,"KHR_gaussian_splatting:SCALE":2,"COLOR_0":3},` +
		`"extensions":{"KHR_gaussian_splatting":{}}}]}],` +
		`"nodes":[{"mesh":0}],"scenes":[{"nodes":[0]}],"scene":0}`
	return glbFile([]byte(doc), bin)
}

// glbFile frames a glTF JSON document and its binary buffer as a GLB: a
// 12-byte header, then a JSON chunk padded with spaces and a BIN chunk padded
// with zeros, each to four bytes.
func glbFile(doc, bin []byte) []byte {
	// Pad each chunk to a four-byte boundary.
	for len(doc)%4 != 0 {
		doc = append(doc, ' ')
	}
	for len(bin)%4 != 0 {
		bin = append(bin, 0)
	}

	// Write the header and both chunks.
	le := binary.LittleEndian
	out := le.AppendUint32(nil, 0x46546c67) // "glTF"
	out = le.AppendUint32(out, 2)
	out = le.AppendUint32(out, uint32(12+8+len(doc)+8+len(bin))) //nolint:gosec
	out = le.AppendUint32(out, uint32(len(doc)))                 //nolint:gosec
	out = le.AppendUint32(out, 0x4e4f534a)                       // "JSON"
	out = append(out, doc...)
	out = le.AppendUint32(out, uint32(len(bin))) //nolint:gosec
	out = le.AppendUint32(out, 0x004e4942)       // "BIN"
	return append(out, bin...)
}
