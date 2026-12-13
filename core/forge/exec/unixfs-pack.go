package space_exec

import (
	"context"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/sirupsen/logrus"
)

// UnixfsPackConfigID is the config ID for the unixfs-pack handler.
const UnixfsPackConfigID = "space-exec/unixfs-pack"

// UnixfsPackConfig configures the unixfs-pack handler.
type UnixfsPackConfig struct {
	// Files maps each output relative path (e.g. "summary.md") to the Forge
	// input name supplying that file's blob bytes.
	Files map[string]string `json:"files"`
	// Output names the Forge output carrying the packed unixfs/fs-node root. Defaults to "tree".
	Output string `json:"output,omitempty"`
}

// MarshalJSONBytes encodes c as deterministic JSON bytes using fastjson.
func (c UnixfsPackConfig) MarshalJSONBytes() []byte {
	// Serialize the sorted file map and optional output port name.
	var arena fastjson.Arena
	obj := arena.NewObject()
	filesObj := arena.NewObject()
	for _, k := range slices.Sorted(maps.Keys(c.Files)) {
		filesObj.Set(k, arena.NewString(c.Files[k]))
	}
	obj.Set("files", filesObj)
	if c.Output != "" {
		obj.Set("output", arena.NewString(c.Output))
	}
	return obj.MarshalTo(nil)
}

// parseUnixfsPackConfig parses and validates the unixfs-pack JSON config.
func parseUnixfsPackConfig(data []byte) (*UnixfsPackConfig, error) {
	// Require a non-empty JSON config declaring at least one file mapping.
	if len(data) == 0 {
		return nil, errors.New("unixfs-pack config is required")
	}
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil, errors.Wrap(err, "parse unixfs-pack config")
	}

	// Read the output-path to input-port map and apply default output port.
	conf := &UnixfsPackConfig{
		Files:  make(map[string]string),
		Output: string(v.GetStringBytes("output")),
	}
	if fv := v.Get("files"); fv != nil {
		fobj, err := fv.Object()
		if err != nil {
			return nil, errors.Wrap(err, "unixfs-pack files must be an object")
		}
		fobj.Visit(func(k []byte, val *fastjson.Value) {
			conf.Files[string(k)] = string(val.GetStringBytes())
		})
	}
	if len(conf.Files) == 0 {
		return nil, errors.New("unixfs-pack requires at least one file mapping")
	}
	if strings.TrimSpace(conf.Output) == "" {
		conf.Output = "tree"
	}
	return conf, nil
}

// unixfsPackHandler packs named Forge blob inputs into a unixfs/fs-node tree
// suitable for committing to a flowgraph/object-sink.
type unixfsPackHandler struct {
	handle forge_target.ExecControllerHandle
	inputs forge_target.InputMap
	conf   *UnixfsPackConfig
}

// Execute reads each mapped blob input, constructs a unixfs/fs-node tree in
// memory without temporary disk directories, and publishes its root BlockRef.
func (h *unixfsPackHandler) Execute(ctx context.Context) error {
	// Assemble an in-memory MapFS from all configured input blobs.
	mapFS := make(fstest.MapFS, len(h.conf.Files))
	ts := h.handle.GetTimestamp()
	modTime := ts.AsTime()
	for _, outPath := range slices.Sorted(maps.Keys(h.conf.Files)) {
		cleanPath := cleanExecRelativePath(outPath)
		if cleanPath == "" {
			return errors.Errorf("invalid output file path %q", outPath)
		}
		data, err := readBlobInput(ctx, h.handle, h.inputs, h.conf.Files[outPath])
		if err != nil {
			return err
		}
		mapFS[cleanPath] = &fstest.MapFile{
			Data:    data,
			Mode:    fs.FileMode(0o644),
			ModTime: modTime,
		}
	}

	// Build the unixfs/fs-node block DAG directly in the execution's World stage.
	var root *block.BlockRef
	if err := h.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Import the in-memory MapFS into a block transaction and retain its root.
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		if err := unixfs_block.CreateFromFS(ctx, bcs, mapFS, ts); err != nil {
			return errors.Wrap(err, "create unixfs tree from inputs")
		}
		var err error
		root, _, err = btx.Write(ctx, true)
		return err
	}); err != nil {
		return err
	}

	// Publish the packed unixfs/fs-node root reference.
	return h.handle.SetOutputs(ctx, forge_value.ValueSlice{
		forge_value.NewValueWithBlockRef(h.conf.Output, root),
	}, true)
}

// NewUnixfsPackHandler constructs a unixfs-pack space exec handler.
func NewUnixfsPackHandler(
	_ context.Context,
	_ *logrus.Entry,
	_ world.WorldState,
	handle forge_target.ExecControllerHandle,
	inputs forge_target.InputMap,
	configData []byte,
) (Handler, error) {
	conf, err := parseUnixfsPackConfig(configData)
	if err != nil {
		return nil, err
	}
	return &unixfsPackHandler{
		handle: handle,
		inputs: inputs,
		conf:   conf,
	}, nil
}

// _ is a type assertion confirming unixfsPackHandler implements Handler.
var _ Handler = (*unixfsPackHandler)(nil)
