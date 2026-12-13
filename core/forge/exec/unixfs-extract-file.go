package space_exec

import (
	"context"
	"io"
	"path"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

// UnixfsExtractFileConfigID is the config ID for the unixfs-extract-file handler.
const UnixfsExtractFileConfigID = "space-exec/unixfs-extract-file"

// UnixfsExtractFileConfig configures the unixfs-extract-file handler.
type UnixfsExtractFileConfig struct {
	// Input names the Forge input holding the UnixFS WorldObjectSnapshot. Defaults to "in".
	Input string `json:"input,omitempty"`
	// FilePath selects the relative path within the UnixFS tree. When empty, the
	// activation's FlowgraphActivationContext.Key is used.
	FilePath string `json:"file_path,omitempty"`
	// Output names the Forge output carrying the extracted file blob. Defaults to "doc".
	Output string `json:"output,omitempty"`
}

// MarshalJSONBytes encodes c as JSON bytes using fastjson without reflection.
func (c UnixfsExtractFileConfig) MarshalJSONBytes() []byte {
	// Populate only non-empty configuration fields.
	var arena fastjson.Arena
	obj := arena.NewObject()
	if c.Input != "" {
		obj.Set("input", arena.NewString(c.Input))
	}
	if c.FilePath != "" {
		obj.Set("file_path", arena.NewString(c.FilePath))
	}
	if c.Output != "" {
		obj.Set("output", arena.NewString(c.Output))
	}
	return obj.MarshalTo(nil)
}

// parseUnixfsExtractFileConfig parses JSON config bytes and applies defaults.
func parseUnixfsExtractFileConfig(data []byte) (*UnixfsExtractFileConfig, error) {
	// Decode the optional JSON payload, allowing empty config for keyed defaults.
	conf := &UnixfsExtractFileConfig{}
	if len(data) > 0 {
		var p fastjson.Parser
		v, err := p.ParseBytes(data)
		if err != nil {
			return nil, errors.Wrap(err, "parse unixfs-extract-file config")
		}
		conf.Input = string(v.GetStringBytes("input"))
		conf.FilePath = string(v.GetStringBytes("file_path"))
		conf.Output = string(v.GetStringBytes("output"))
	}

	// Fill default input and output port names.
	if strings.TrimSpace(conf.Input) == "" {
		conf.Input = "in"
	}
	if strings.TrimSpace(conf.Output) == "" {
		conf.Output = "doc"
	}
	return conf, nil
}

// unixfsExtractFileHandler reads one file from an input UnixFS snapshot and
// emits its content as a standalone content-addressed blob output.
type unixfsExtractFileHandler struct {
	handle forge_target.ExecControllerHandle
	inputs forge_target.InputMap
	conf   *UnixfsExtractFileConfig
}

// Execute extracts the target file from the input UnixFS snapshot and emits its
// content-addressed blob reference without copying the tree to disk.
func (h *unixfsExtractFileHandler) Execute(ctx context.Context) error {
	// Resolve the file path from config or from the keyed activation context.
	filePath := cleanExecRelativePath(h.conf.FilePath)
	if filePath == "" {
		actKey, err := readActivationKey(ctx, h.handle, h.inputs)
		if err != nil {
			return err
		}
		filePath = cleanExecRelativePath(actKey)
	}
	if filePath == "" {
		return errors.New("unixfs-extract-file requires file_path or a keyed activation")
	}

	// Read the target file directly from the input UnixFS cursor and store its blob.
	var blobRef *block.BlockRef
	err := h.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the input UnixFS snapshot read-only.
		rootHandle, err := forge_lib_util_inputfs.Open(ctx, cs, h.inputs, h.conf.Input)
		if err != nil {
			return err
		}
		defer rootHandle.Release()

		// Walk the relative path to the target file handle.
		fileHandle, _, err := rootHandle.LookupPath(ctx, filePath)
		if err != nil {
			return errors.Wrapf(err, "lookup %q", filePath)
		}
		defer fileHandle.Release()

		// Read the file's full content bytes.
		var data []byte
		buf := make([]byte, 64*1024)
		var off int64
		for {
			n, rerr := fileHandle.ReadAt(ctx, off, buf)
			if n > 0 {
				data = append(data, buf[:n]...)
				off += n
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return errors.Wrapf(rerr, "read %q", filePath)
			}
		}

		// Store the file bytes as a standalone content-addressed blob block.
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		if _, err := blob.BuildBlobWithBytes(ctx, data, bcs); err != nil {
			return errors.Wrap(err, "build extracted file blob")
		}
		blobRef, _, err = btx.Write(ctx, true)
		return err
	})
	if err != nil {
		return err
	}

	// Publish the content-addressed blob reference on the configured output port.
	return h.handle.SetOutputs(ctx, forge_value.ValueSlice{
		forge_value.NewValueWithBlockRef(h.conf.Output, blobRef),
	}, true)
}

// readActivationKey extracts FlowgraphActivationContext.Key from the Task inputs.
func readActivationKey(
	ctx context.Context,
	handle forge_target.ExecControllerHandle,
	inputs forge_target.InputMap,
) (string, error) {
	// Look up the reserved flowgraph/context input when present.
	raw, ok := inputs[s4wave_flowgraph.ActivationContextInputName]
	if !ok {
		return "", nil
	}
	val, err := forge_target.InputValueToValue(raw)
	if err != nil || val == nil || val.IsEmpty() {
		return "", err
	}

	// Decode FlowgraphActivationContext from its block.
	var actCtx *s4wave_flowgraph.FlowgraphActivationContext
	if _, err := forge_target.AccessValue(ctx, handle, val, func(cursor *block.Cursor) error {
		var uerr error
		actCtx, uerr = block.UnmarshalBlock[s4wave_flowgraph.FlowgraphActivationContext](ctx, cursor)
		return uerr
	}); err != nil {
		return "", err
	}
	return actCtx.GetKey(), nil
}

// cleanExecRelativePath cleans a slash-separated relative path and rejects traversal.
func cleanExecRelativePath(raw string) string {
	// Trim whitespace and leading slashes before normalizing the path.
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed == "" || trimmed == "." {
		return ""
	}

	// Clean the path and reject any parent-directory traversal.
	cleaned := path.Clean(trimmed)
	if cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return ""
	}
	return cleaned
}

// readBlobInput fetches the bytes of a named Forge blob input.
func readBlobInput(
	ctx context.Context,
	handle forge_target.ExecControllerHandle,
	inputs forge_target.InputMap,
	name string,
) ([]byte, error) {
	// Resolve the named input value.
	raw, ok := inputs[name]
	if !ok {
		return nil, errors.Errorf("missing input %q", name)
	}
	val, err := forge_target.InputValueToValue(raw)
	if err != nil {
		return nil, errors.Wrapf(err, "resolve input %q", name)
	}
	if val == nil || val.IsEmpty() {
		return nil, errors.Errorf("input %q is empty", name)
	}

	// Fetch the blob bytes through the execution handle.
	var data []byte
	if _, err := forge_target.AccessValue(ctx, handle, val, func(cursor *block.Cursor) error {
		var ferr error
		data, ferr = blob.FetchToBytes(ctx, cursor)
		return ferr
	}); err != nil {
		return nil, errors.Wrapf(err, "read blob input %q", name)
	}
	return data, nil
}

// NewUnixfsExtractFileHandler constructs a unixfs-extract-file space exec handler.
func NewUnixfsExtractFileHandler(
	_ context.Context,
	_ *logrus.Entry,
	_ world.WorldState,
	handle forge_target.ExecControllerHandle,
	inputs forge_target.InputMap,
	configData []byte,
) (Handler, error) {
	conf, err := parseUnixfsExtractFileConfig(configData)
	if err != nil {
		return nil, err
	}
	return &unixfsExtractFileHandler{
		handle: handle,
		inputs: inputs,
		conf:   conf,
	}, nil
}

// _ is a type assertion confirming unixfsExtractFileHandler implements Handler.
var _ Handler = (*unixfsExtractFileHandler)(nil)
