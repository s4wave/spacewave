// Package apriltag finds tag36h11 AprilTags in grayscale pictures and estimates
// each tag's pose. It runs the AprilRobotics library (BSD-2-Clause, see
// LICENSE.apriltag.md), built to WASI by wasm/build.bash, under wazero, so it
// needs no cgo on any platform.
package apriltag

import (
	"context"
	_ "embed"
	"math"
	"sync"

	"github.com/pkg/errors"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// detectorWasm is the WASI reactor that wasm/build.bash builds.
//
//go:embed apriltag.wasm
var detectorWasm []byte

// recordDoubles is the size of one detection record that at_detect writes.
const recordDoubles = 26

// maxSide bounds a picture's width and height in pixels.
const maxSide = 1 << 14

// maxDetections bounds the records one picture returns.
const maxDetections = 64

// TagCells is the width of a rendered tag in cells, including its white ring.
// The black square that the tag size measures spans the 8 cells inside it.
const TagCells = 10

// compiled is the process's one runtime and compiled detector. Each Detector
// instantiates its own module, with its own memory, from it.
var compiled = sync.OnceValues(func() (*detectorModule, error) {
	// The runtime lives for the process, with the WASI imports the module uses.
	ctx := context.Background()
	r := wazero.NewRuntime(ctx)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, r); err != nil {
		return nil, errors.Wrap(err, "instantiate WASI")
	}

	// Compile once; instantiation is cheap.
	mod, err := r.CompileModule(ctx, detectorWasm)
	if err != nil {
		return nil, errors.Wrap(err, "compile the AprilTag detector")
	}
	return &detectorModule{runtime: r, module: mod}, nil
})

// detectorModule is a compiled detector and the runtime that holds it.
type detectorModule struct {
	runtime wazero.Runtime
	module  wazero.CompiledModule
}

// Detector finds tags in pictures of one size at a time. It is not safe for
// concurrent use.
type Detector struct {
	// mod is this detector's module instance.
	mod api.Module
	// detect, render, alloc and free are the module's exports.
	detect, render, alloc, free api.Function
	// picture is the module buffer for pictures, of pictureSize bytes.
	picture, pictureSize uint32
	// params holds the tag size and intrinsics, followed by the records.
	params uint32
}

// NewDetector instantiates a detector. decimate is the input decimation, such
// as 2 to detect on a half-size picture, which is faster but sees less far.
func NewDetector(ctx context.Context, decimate float32) (*Detector, error) {
	// Instantiate a module with its own memory from the shared compilation.
	m, err := compiled()
	if err != nil {
		return nil, err
	}
	mod, err := m.runtime.InstantiateModule(ctx, m.module, wazero.NewModuleConfig().WithName("").WithStartFunctions("_initialize"))
	if err != nil {
		return nil, errors.Wrap(err, "instantiate the AprilTag detector")
	}
	d := &Detector{
		mod:    mod,
		detect: mod.ExportedFunction("at_detect"),
		render: mod.ExportedFunction("at_render"),
		alloc:  mod.ExportedFunction("at_alloc"),
		free:   mod.ExportedFunction("at_free"),
	}

	// Build the detector and the parameter and record buffer.
	if res, err := mod.ExportedFunction("at_init").Call(ctx, api.EncodeF32(decimate)); err != nil || api.DecodeI32(res[0]) != 0 {
		_ = mod.Close(ctx)
		return nil, errors.Wrap(cmpErr(err, "the detector did not start"), "start the AprilTag detector")
	}
	if d.params, err = d.allocate(ctx, (5+recordDoubles*maxDetections)*8); err != nil {
		_ = mod.Close(ctx)
		return nil, err
	}
	return d, nil
}

// Detect finds the tags in a grayscale picture of width by height bytes and
// estimates each pose for tags of tagSize, the black square's width.
func (d *Detector) Detect(ctx context.Context, gray []byte, width, height int, tagSize float64, cam Camera) ([]Detection, error) {
	// Copy the picture into a buffer that fits it.
	if width <= 0 || height <= 0 || width > maxSide || height > maxSide || len(gray) < width*height {
		return nil, errors.New("picture is smaller than its size, or a side exceeds 16384")
	}
	w, h := uint32(width), uint32(height) //nolint:gosec // bounded by maxSide
	size := w * h
	if err := d.reserve(ctx, size); err != nil {
		return nil, err
	}
	mem := d.mod.Memory()
	if !mem.Write(d.picture, gray[:size]) {
		return nil, errors.New("picture does not fit the detector's memory")
	}

	// Pass the tag size and intrinsics beside the record buffer.
	for i, v := range [5]float64{tagSize, cam.Fx, cam.Fy, cam.Cx, cam.Cy} {
		mem.WriteFloat64Le(d.params+uint32(i)*8, v)
	}

	// Detect into the record buffer.
	out := d.params + 5*8
	res, err := d.detect.Call(ctx, uint64(d.picture), uint64(w), uint64(h), uint64(w), uint64(d.params), uint64(out), maxDetections)
	if err != nil {
		return nil, errors.Wrap(err, "detect tags")
	}

	// Decode each record.
	n := min(api.DecodeU32(res[0]), maxDetections)
	raw, ok := mem.Read(out, n*recordDoubles*8)
	if !ok {
		return nil, errors.New("detections are outside the detector's memory")
	}
	detections := make([]Detection, n)
	for i := range detections {
		detections[i] = decodeDetection(raw[i*recordDoubles*8:])
	}
	return detections, nil
}

// reserve grows the picture buffer to at least size bytes.
func (d *Detector) reserve(ctx context.Context, size uint32) error {
	// Keep a buffer that already fits.
	if size <= d.pictureSize {
		return nil
	}

	// Release the smaller buffer before allocating its replacement.
	if d.picture != 0 {
		if _, err := d.free.Call(ctx, uint64(d.picture)); err != nil {
			return err
		}
		d.picture, d.pictureSize = 0, 0
	}
	picture, err := d.allocate(ctx, size)
	if err != nil {
		return err
	}
	d.picture, d.pictureSize = picture, size
	return nil
}

// Render returns the tag's TagCells by TagCells cells in row order, 0 for
// black and 255 for white.
func (d *Detector) Render(ctx context.Context, id int) ([]byte, error) {
	// Draw the tag into the record buffer, then copy it out.
	if id < 0 || id > math.MaxInt32 {
		return nil, errors.Errorf("tag36h11 has no tag %d", id)
	}
	out := d.params + 5*8
	res, err := d.render.Call(ctx, api.EncodeI32(int32(id)), uint64(out)) //nolint:gosec // bounded above
	if err != nil {
		return nil, err
	}
	if api.DecodeI32(res[0]) != 0 {
		return nil, errors.Errorf("tag36h11 has no tag %d", id)
	}
	cells, ok := d.mod.Memory().Read(out, TagCells*TagCells)
	if !ok {
		return nil, errors.New("tag is outside the detector's memory")
	}
	return append([]byte(nil), cells...), nil
}

// Close releases the detector's module instance.
func (d *Detector) Close(ctx context.Context) error {
	return d.mod.Close(ctx)
}

// allocate reserves n bytes of module memory.
func (d *Detector) allocate(ctx context.Context, n uint32) (uint32, error) {
	// malloc returns 0 when the module's memory cannot grow.
	res, err := d.alloc.Call(ctx, uint64(n))
	if err != nil || res[0] == 0 {
		return 0, errors.Wrap(cmpErr(err, "out of memory"), "allocate detector memory")
	}
	return api.DecodeU32(res[0]), nil
}

// cmpErr returns err, or a new error with msg when err is nil.
func cmpErr(err error, msg string) error {
	if err != nil {
		return err
	}
	return errors.New(msg)
}
