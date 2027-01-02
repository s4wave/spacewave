package s4wave_scene_capture

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

const (
	// InputCapture names the generate-scan Step's input: a UnixFS directory
	// holding the PLY capture file.
	InputCapture = "capture"
	// DefaultCaptureFile is the default PLY capture file name in InputCapture.
	DefaultCaptureFile = "capture.ply"
	// ScanTileFile is the relative path of the root Gaussian splat GLB tile
	// referenced by SceneFile in a generated scan directory.
	ScanTileFile = "tiles/0.glb"

	// maxScanGaussians bounds vertex count for one deterministic in-memory
	// capture conversion.
	maxScanGaussians = 1 << 20
	// maxCaptureBytes bounds the input PLY file read by the generate-scan Step.
	maxCaptureBytes = 64 << 20
	// defaultLogScale is the fallback log-scale (~3 cm radius) when a point
	// capture omits explicit Gaussian scales.
	defaultLogScale = float32(-3.5)
	// minHalfExtentMeters ensures degenerate planar or single-point captures
	// still carry a non-empty 3D Tiles bounding box.
	minHalfExtentMeters = 0.01
	// glbMagic is the 4-byte little-endian magic header of a binary glTF 2.0.
	glbMagic = 0x46546c67
	// glbVersion is the binary glTF version written by BuildScanGLB.
	glbVersion = 2
	// glbChunkJSON is the little-endian chunk type "JSON".
	glbChunkJSON = 0x4e4f534a
	// glbChunkBIN is the little-endian chunk type "BIN\0".
	glbChunkBIN = 0x004e4942
	// gltfFloatComponent is the WebGL/glTF componentType for 32-bit float.
	gltfFloatComponent = 5126
	// gltfModePoints is the glTF primitive mode for POINTS.
	gltfModePoints = 0
	// gaussianSplatExtension is the glTF extension name for 3D Gaussians.
	gaussianSplatExtension = "KHR_gaussian_splatting"
)

// Gaussian is one 3D Gaussian primitive parsed from a sample capture and
// encoded into a Scene scan tile.
type Gaussian struct {
	// Position is the Gaussian center in meters in a right-handed +Y up frame.
	Position [3]float32
	// Rotation is the unit quaternion (x, y, z, w) orienting the Gaussian.
	Rotation [4]float32
	// Scale is the per-axis log-scale (sx, sy, sz).
	Scale [3]float32
	// Opacity is the scalar opacity in [0, 1].
	Opacity float32
	// Color is the degree-0 RGB color in [0, 1].
	Color [3]float32
}

// plyHeader holds parsed vertex column indices from an ASCII PLY header.
type plyHeader struct {
	// vertexCount is the number of vertex rows declared by element vertex.
	vertexCount int
	// propCount is the number of scalar properties per vertex row.
	propCount int
	// cols maps property name to column index within a vertex row.
	cols map[string]int
}

// ParseCapturePLY parses an ASCII PLY point or Gaussian splat capture into
// validated Gaussians. It requires x, y and z properties with finite numbers
// and fills optional scale, rotation, opacity and color attributes with
// deterministic defaults when absent.
func ParseCapturePLY(r io.Reader) ([]Gaussian, error) {
	// Read the PLY header and locate vertex property columns.
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	hdr, err := parsePLYHeader(sc)
	if err != nil {
		return nil, err
	}

	// Parse each declared vertex row into a validated Gaussian.
	out := make([]Gaussian, 0, hdr.vertexCount)
	for i := range hdr.vertexCount {
		line, ok := nextNonEmptyLine(sc)
		if !ok {
			if scErr := sc.Err(); scErr != nil {
				return nil, errors.Wrap(scErr, "read capture ply")
			}
			return nil, errors.Errorf("capture ply truncated at vertex %d of %d", i, hdr.vertexCount)
		}
		g, err := parsePLYVertex(line, hdr)
		if err != nil {
			return nil, errors.Wrapf(err, "vertex %d", i)
		}
		out = append(out, g)
	}
	if scErr := sc.Err(); scErr != nil {
		return nil, errors.Wrap(scErr, "read capture ply")
	}
	return out, nil
}

// parsePLYHeader reads and validates the ASCII PLY header up to end_header.
func parsePLYHeader(sc *bufio.Scanner) (*plyHeader, error) {
	// Require the magic "ply" line first.
	first, ok := nextNonEmptyLine(sc)
	if !ok || first != "ply" {
		return nil, errors.New("capture is not a PLY file: missing ply header")
	}

	// Walk header lines until end_header, tracking vertex properties.
	hdr := &plyHeader{vertexCount: -1, cols: make(map[string]int)}
	ascii := false
	inVertex := false
	ended := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "comment") {
			continue
		}
		if line == "end_header" {
			ended = true
			break
		}
		fields := strings.Fields(line)
		switch fields[0] {
		case "format":
			if len(fields) < 2 || fields[1] != "ascii" {
				return nil, errors.Errorf("unsupported PLY format %q, want ascii", line)
			}
			ascii = true
		case "element":
			if len(fields) < 3 {
				return nil, errors.Errorf("malformed PLY element line %q", line)
			}
			inVertex = fields[1] == "vertex"
			if inVertex {
				n, err := strconv.Atoi(fields[2])
				if err != nil || n <= 0 || n > maxScanGaussians {
					return nil, errors.Errorf("invalid PLY vertex count %q", fields[2])
				}
				hdr.vertexCount = n
			}
		case "property":
			if !inVertex {
				continue
			}
			if len(fields) < 3 || fields[1] == "list" {
				return nil, errors.Errorf("unsupported PLY vertex property %q", line)
			}
			hdr.cols[fields[len(fields)-1]] = hdr.propCount
			hdr.propCount++
		}
	}
	if err := sc.Err(); err != nil {
		return nil, errors.Wrap(err, "read PLY header")
	}

	// Verify required header declarations and coordinate properties.
	if !ended {
		return nil, errors.New("PLY header missing end_header")
	}
	if !ascii {
		return nil, errors.New("PLY header missing format ascii declaration")
	}
	if hdr.vertexCount <= 0 {
		return nil, errors.New("PLY header missing positive element vertex")
	}
	for _, axis := range []string{"x", "y", "z"} {
		if _, ok := hdr.cols[axis]; !ok {
			return nil, errors.Errorf("PLY vertex missing required property %q", axis)
		}
	}
	return hdr, nil
}

// nextNonEmptyLine returns the next non-blank line from sc.
func nextNonEmptyLine(sc *bufio.Scanner) (string, bool) {
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			return line, true
		}
	}
	return "", false
}

// parsePLYVertex decodes one vertex line using the column map in hdr.
func parsePLYVertex(line string, hdr *plyHeader) (Gaussian, error) {
	// Parse all declared scalar columns as finite numbers. A Gaussian holds
	// float32, so a larger number is not finite there.
	fields := strings.Fields(line)
	if len(fields) < hdr.propCount {
		return Gaussian{}, errors.Errorf("got %d columns, want %d", len(fields), hdr.propCount)
	}
	readCol := func(name string) (float64, bool, error) {
		// Look up the column index and parse a finite float64.
		idx, ok := hdr.cols[name]
		if !ok {
			return 0, false, nil
		}
		v, err := strconv.ParseFloat(fields[idx], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(float64(float32(v)), 0) {
			return 0, true, errors.Errorf("property %q value %q is not a finite number", name, fields[idx])
		}
		return v, true, nil
	}

	// Read required position coordinates.
	var g Gaussian
	for i, axis := range []string{"x", "y", "z"} {
		v, _, err := readCol(axis)
		if err != nil {
			return Gaussian{}, err
		}
		g.Position[i] = float32(v)
	}

	// Read optional log-scales or apply the default radius.
	g.Scale = [3]float32{defaultLogScale, defaultLogScale, defaultLogScale}
	for i, name := range []string{"scale_0", "scale_1", "scale_2"} {
		if v, ok, err := readCol(name); err != nil {
			return Gaussian{}, err
		} else if ok {
			g.Scale[i] = float32(v)
		}
	}

	// Read optional orientation quaternion and normalize it.
	g.Rotation = [4]float32{0, 0, 0, 1}
	var rq [4]float64
	hasRot := false
	for i, name := range []string{"rot_0", "rot_1", "rot_2", "rot_3"} {
		v, ok, err := readCol(name)
		if err != nil {
			return Gaussian{}, err
		}
		if ok {
			rq[i] = v
			hasRot = true
		}
	}
	if hasRot {
		norm := math.Sqrt(rq[0]*rq[0] + rq[1]*rq[1] + rq[2]*rq[2] + rq[3]*rq[3])
		if norm > 0 {
			g.Rotation = [4]float32{
				float32(rq[0] / norm),
				float32(rq[1] / norm),
				float32(rq[2] / norm),
				float32(rq[3] / norm),
			}
		}
	}

	// Read optional opacity clamped to [0, 1].
	g.Opacity = 1
	if v, ok, err := readCol("opacity"); err != nil {
		return Gaussian{}, err
	} else if ok {
		g.Opacity = float32(min(max(v, 0), 1))
	}

	// Read optional color from SH DC coefficients or RGB channels.
	g.Color = [3]float32{0.8, 0.8, 0.8}
	hasDC := false
	for i, name := range []string{"f_dc_0", "f_dc_1", "f_dc_2"} {
		if v, ok, err := readCol(name); err != nil {
			return Gaussian{}, err
		} else if ok {
			g.Color[i] = float32(v)
			hasDC = true
		}
	}
	if !hasDC {
		for i, name := range []string{"red", "green", "blue"} {
			if v, ok, err := readCol(name); err != nil {
				return Gaussian{}, err
			} else if ok {
				if v > 1 {
					v /= 255
				}
				g.Color[i] = float32(min(max(v, 0), 1))
			}
		}
	}
	return g, nil
}

// packGaussianBin encodes all Gaussian attribute arrays sequentially into a
// 4-byte-aligned little-endian float32 BIN chunk.
func packGaussianBin(gaussians []Gaussian) []byte {
	// Allocate the exact packed byte capacity for all five attributes.
	count := len(gaussians)
	binData := make([]byte, 0, count*14*4)
	appendFloat32 := func(v float32) {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], math.Float32bits(v))
		binData = append(binData, b[:]...)
	}

	// Write position and rotation attribute arrays.
	for _, g := range gaussians {
		appendFloat32(g.Position[0])
		appendFloat32(g.Position[1])
		appendFloat32(g.Position[2])
	}
	for _, g := range gaussians {
		appendFloat32(g.Rotation[0])
		appendFloat32(g.Rotation[1])
		appendFloat32(g.Rotation[2])
		appendFloat32(g.Rotation[3])
	}

	// Write scale, opacity and degree-0 color attribute arrays.
	for _, g := range gaussians {
		appendFloat32(g.Scale[0])
		appendFloat32(g.Scale[1])
		appendFloat32(g.Scale[2])
	}
	for _, g := range gaussians {
		appendFloat32(g.Opacity)
	}
	for _, g := range gaussians {
		appendFloat32(g.Color[0])
		appendFloat32(g.Color[1])
		appendFloat32(g.Color[2])
	}
	for len(binData)%4 != 0 {
		binData = append(binData, 0)
	}
	return binData
}

// formatFloat32 formats v as a deterministic JSON number.
func formatFloat32(v float32) string {
	return strconv.FormatFloat(float64(v), 'g', -1, 32)
}

// formatFloat64 formats v as a deterministic JSON number.
func formatFloat64(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// encodeGLTFJSON builds the deterministic glTF 2.0 JSON chunk for a raw
// KHR_gaussian_splatting tile without reflection.
func encodeGLTFJSON(count, binLen int, minPos, maxPos [3]float32) []byte {
	// Compute contiguous bufferView offsets and lengths.
	posLen := count * 3 * 4
	rotLen := count * 4 * 4
	scaleLen := count * 3 * 4
	opacityLen := count * 4
	colorLen := count * 3 * 4

	// Format the glTF JSON document in deterministic field order.
	var buf bytes.Buffer
	const gltfFmt = `{"asset":{"version":"2.0"},"extensionsUsed":[%q],"extensionsRequired":[%q],` +
		`"scene":0,"scenes":[{"nodes":[0]}],"nodes":[{"mesh":0}],` +
		`"meshes":[{"primitives":[{"mode":%d,"attributes":{` +
		`"POSITION":0,"KHR_gaussian_splatting:ROTATION":1,"KHR_gaussian_splatting:SCALE":2,` +
		`"KHR_gaussian_splatting:OPACITY":3,"KHR_gaussian_splatting:SH_DEGREE_0_COEF_0":4},` +
		`"extensions":{"KHR_gaussian_splatting":{"kernel":"ellipse","projection":"perspective",` +
		`"sortingMethod":"cameraDistance","colorSpace":"srgb_rec709_display"}}}]}],` +
		`"buffers":[{"byteLength":%d}],` +
		`"bufferViews":[{"buffer":0,"byteOffset":0,"byteLength":%d},` +
		`{"buffer":0,"byteOffset":%d,"byteLength":%d},{"buffer":0,"byteOffset":%d,"byteLength":%d},` +
		`{"buffer":0,"byteOffset":%d,"byteLength":%d},{"buffer":0,"byteOffset":%d,"byteLength":%d}],` +
		`"accessors":[{"bufferView":0,"componentType":%d,"count":%d,"type":"VEC3",` +
		`"min":[%s,%s,%s],"max":[%s,%s,%s]},` +
		`{"bufferView":1,"componentType":%d,"count":%d,"type":"VEC4"},` +
		`{"bufferView":2,"componentType":%d,"count":%d,"type":"VEC3"},` +
		`{"bufferView":3,"componentType":%d,"count":%d,"type":"SCALAR"},` +
		`{"bufferView":4,"componentType":%d,"count":%d,"type":"VEC3"}]}`
	fmt.Fprintf(&buf, gltfFmt,
		gaussianSplatExtension, gaussianSplatExtension, gltfModePoints,
		binLen,
		posLen,
		posLen, rotLen,
		posLen+rotLen, scaleLen,
		posLen+rotLen+scaleLen, opacityLen,
		posLen+rotLen+scaleLen+opacityLen, colorLen,
		gltfFloatComponent, count,
		formatFloat32(minPos[0]), formatFloat32(minPos[1]), formatFloat32(minPos[2]),
		formatFloat32(maxPos[0]), formatFloat32(maxPos[1]), formatFloat32(maxPos[2]),
		gltfFloatComponent, count,
		gltfFloatComponent, count,
		gltfFloatComponent, count,
		gltfFloatComponent, count,
	)

	// Pad the JSON chunk to a 4-byte boundary with ASCII spaces.
	for buf.Len()%4 != 0 {
		_ = buf.WriteByte(' ')
	}
	return buf.Bytes()
}

// BuildScanGLB encodes gaussians into a binary glTF 2.0 (.glb) tile using the
// uncompressed KHR_gaussian_splatting extension.
func BuildScanGLB(gaussians []Gaussian) ([]byte, error) {
	// Require at least one Gaussian and compute position bounds.
	count := len(gaussians)
	if count == 0 {
		return nil, errors.New("cannot build scan GLB from zero gaussians")
	}
	minPos, maxPos, err := gaussianBounds(gaussians)
	if err != nil {
		return nil, err
	}

	// Pack the BIN chunk and encode the padded glTF JSON chunk.
	binData := packGaussianBin(gaussians)
	jsonData := encodeGLTFJSON(count, len(binData), minPos, maxPos)

	// Write the 12-byte GLB header.
	totalLen := 12 + 8 + len(jsonData) + 8 + len(binData)
	out := bytes.NewBuffer(make([]byte, 0, totalLen))
	writeU32 := func(v uint32) {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], v)
		_, _ = out.Write(b[:])
	}
	writeU32(glbMagic)
	writeU32(glbVersion)
	writeU32(uint32(totalLen)) //nolint:gosec

	// Write the JSON chunk followed by the BIN chunk.
	writeU32(uint32(len(jsonData))) //nolint:gosec
	writeU32(glbChunkJSON)
	_, _ = out.Write(jsonData)
	writeU32(uint32(len(binData))) //nolint:gosec
	writeU32(glbChunkBIN)
	_, _ = out.Write(binData)
	return out.Bytes(), nil
}

// BuildScanTileset encodes a 3D Tiles 1.1 tileset.json whose bounding box
// wraps gaussians and whose root tile references tileURI.
func BuildScanTileset(gaussians []Gaussian, tileURI string) ([]byte, error) {
	// Validate inputs and compute the axis-aligned bounding box.
	if len(gaussians) == 0 {
		return nil, errors.New("cannot build tileset from zero gaussians")
	}
	if strings.TrimSpace(tileURI) == "" {
		return nil, errors.New("tileset content uri is empty")
	}
	minPos, maxPos, err := gaussianBounds(gaussians)
	if err != nil {
		return nil, err
	}

	// Derive box center and positive half-extents.
	cx := (float64(minPos[0]) + float64(maxPos[0])) / 2
	cy := (float64(minPos[1]) + float64(maxPos[1])) / 2
	cz := (float64(minPos[2]) + float64(maxPos[2])) / 2
	hx := max((float64(maxPos[0])-float64(minPos[0]))/2, minHalfExtentMeters)
	hy := max((float64(maxPos[1])-float64(minPos[1]))/2, minHalfExtentMeters)
	hz := max((float64(maxPos[2])-float64(minPos[2]))/2, minHalfExtentMeters)

	// Encode the deterministic 3D Tiles 1.1 JSON document without reflection.
	diag := 2 * math.Sqrt(hx*hx+hy*hy+hz*hz)
	var buf bytes.Buffer
	const tilesetFmt = "{\n  \"asset\": {\n    \"version\": \"1.1\"\n  },\n" +
		"  \"geometricError\": %s,\n  \"root\": {\n    \"boundingVolume\": {\n" +
		"      \"box\": [%s, %s, %s, %s, 0, 0, 0, %s, 0, 0, 0, %s]\n    },\n" +
		"    \"geometricError\": 0,\n    \"refine\": \"REPLACE\",\n" +
		"    \"content\": {\n      \"uri\": %s\n    }\n  }\n}\n"
	fmt.Fprintf(&buf, tilesetFmt,
		formatFloat64(max(diag, 1.0)),
		formatFloat64(cx), formatFloat64(cy), formatFloat64(cz),
		formatFloat64(hx), formatFloat64(hy), formatFloat64(hz),
		strconv.Quote(tileURI),
	)
	return buf.Bytes(), nil
}

// BuildScanFiles parses an ASCII PLY capture and builds the deterministic
// 3D Tiles tileset.json and root KHR_gaussian_splatting GLB tile.
func BuildScanFiles(capturePLY []byte) (tilesetJSON []byte, tileGLB []byte, err error) {
	// Parse the PLY capture and build the GLB and tileset JSON in order.
	gaussians, err := ParseCapturePLY(bytes.NewReader(capturePLY))
	if err != nil {
		return nil, nil, err
	}
	tileGLB, err = BuildScanGLB(gaussians)
	if err != nil {
		return nil, nil, err
	}
	tilesetJSON, err = BuildScanTileset(gaussians, ScanTileFile)
	if err != nil {
		return nil, nil, err
	}
	return tilesetJSON, tileGLB, nil
}

// SampleCapturePLY returns a deterministic ASCII PLY room capture with eight
// 3D Gaussians that turns into a loadable Scene scan without external files.
func SampleCapturePLY() []byte {
	return []byte(strings.Join([]string{
		"ply",
		"format ascii 1.0",
		"comment deterministic sample room capture",
		"element vertex 8",
		"property float x",
		"property float y",
		"property float z",
		"property float scale_0",
		"property float scale_1",
		"property float scale_2",
		"property float rot_0",
		"property float rot_1",
		"property float rot_2",
		"property float rot_3",
		"property float opacity",
		"property float f_dc_0",
		"property float f_dc_1",
		"property float f_dc_2",
		"end_header",
		"-2.0 0.0 -2.0 -3.0 -3.0 -3.0 0.0 0.0 0.0 1.0 0.95 0.72 0.74 0.76",
		"2.0 0.0 -2.0 -3.0 -3.0 -3.0 0.0 0.0 0.0 1.0 0.95 0.72 0.74 0.76",
		"2.0 0.0 2.0 -3.0 -3.0 -3.0 0.0 0.0 0.0 1.0 0.95 0.72 0.74 0.76",
		"-2.0 0.0 2.0 -3.0 -3.0 -3.0 0.0 0.0 0.0 1.0 0.95 0.72 0.74 0.76",
		"-1.0 1.2 -1.0 -3.2 -3.2 -3.2 0.0 0.0 0.0 1.0 0.90 0.30 0.65 0.90",
		"1.0 1.2 -1.0 -3.2 -3.2 -3.2 0.0 0.0 0.0 1.0 0.90 0.90 0.55 0.25",
		"0.0 0.8 0.5 -2.8 -2.8 -2.8 0.0 0.0 0.0 1.0 0.98 0.45 0.80 0.45",
		"0.0 2.4 0.0 -2.5 -2.5 -2.5 0.0 0.0 0.0 1.0 0.85 0.95 0.95 0.90",
		"",
	}, "\n"))
}

// gaussianBounds validates finite coordinates across gaussians and returns
// their component-wise minimum and maximum positions.
func gaussianBounds(gaussians []Gaussian) (minPos, maxPos [3]float32, err error) {
	// Initialize bounds from the first Gaussian after checking finiteness.
	for i, g := range gaussians {
		for _, v := range g.Position {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return minPos, maxPos, errors.Errorf("gaussian %d has non-finite position", i)
			}
		}
		if i == 0 {
			minPos = g.Position
			maxPos = g.Position
			continue
		}
		for axis := range 3 {
			if g.Position[axis] < minPos[axis] {
				minPos[axis] = g.Position[axis]
			}
			if g.Position[axis] > maxPos[axis] {
				maxPos[axis] = g.Position[axis]
			}
		}
	}
	return minPos, maxPos, nil
}
