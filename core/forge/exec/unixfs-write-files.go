package space_exec

import (
	"bytes"
	"context"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/sirupsen/logrus"
)

// UnixfsWriteFilesConfigID is the config ID for the unixfs-write-files handler.
const UnixfsWriteFilesConfigID = "space-exec/unixfs-write-files"

// UnixfsWriteFilesConfig configures the unixfs-write-files handler for optional
// in-place updates to an existing UnixFS World object.
type UnixfsWriteFilesConfig struct {
	// ObjectKey is the target UnixFS World object key. When empty, TargetInput
	// must supply a WorldObjectSnapshot carrying the key.
	ObjectKey string `json:"object_key,omitempty"`
	// TargetInput optionally names a Forge input holding the target UnixFS
	// WorldObjectSnapshot when ObjectKey is omitted.
	TargetInput string `json:"target_input,omitempty"`
	// Files maps each output relative path template (supporting "{{key}}" and
	// "{{stem}}") to the Forge input name supplying that file's blob bytes.
	Files map[string]string `json:"files"`
	// Output names the completion marker output port. Defaults to "done".
	Output string `json:"output,omitempty"`
}

// MarshalJSONBytes encodes c as deterministic JSON bytes using fastjson.
func (c UnixfsWriteFilesConfig) MarshalJSONBytes() []byte {
	// Serialize target object identifiers when configured.
	var arena fastjson.Arena
	obj := arena.NewObject()
	if c.ObjectKey != "" {
		obj.Set("object_key", arena.NewString(c.ObjectKey))
	}
	if c.TargetInput != "" {
		obj.Set("target_input", arena.NewString(c.TargetInput))
	}

	// Serialize the sorted file map and optional output port name.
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

// parseUnixfsWriteFilesConfig parses and validates unixfs-write-files JSON config.
func parseUnixfsWriteFilesConfig(data []byte) (*UnixfsWriteFilesConfig, error) {
	// Decode the required configuration with fastjson.
	if len(data) == 0 {
		return nil, errors.New("unixfs-write-files config is required")
	}
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil, errors.Wrap(err, "parse unixfs-write-files config")
	}

	// Populate config fields and validate at least one file mapping exists.
	conf := &UnixfsWriteFilesConfig{
		ObjectKey:   string(v.GetStringBytes("object_key")),
		TargetInput: string(v.GetStringBytes("target_input")),
		Files:       make(map[string]string),
		Output:      string(v.GetStringBytes("output")),
	}
	if fv := v.Get("files"); fv != nil {
		fobj, err := fv.Object()
		if err != nil {
			return nil, errors.Wrap(err, "unixfs-write-files files must be an object")
		}
		fobj.Visit(func(k []byte, val *fastjson.Value) {
			conf.Files[string(k)] = string(val.GetStringBytes())
		})
	}
	if len(conf.Files) == 0 {
		return nil, errors.New("unixfs-write-files requires at least one file mapping")
	}
	if strings.TrimSpace(conf.Output) == "" {
		conf.Output = "done"
	}
	return conf, nil
}

// unixfsWriteFilesHandler batches named Forge blob inputs into a single
// BatchFSWriter commit on a target UnixFS World object.
type unixfsWriteFilesHandler struct {
	ws     world.WorldState
	handle forge_target.ExecControllerHandle
	inputs forge_target.InputMap
	conf   *UnixfsWriteFilesConfig
}

// Execute writes all mapped blob inputs into the target UnixFS World object in
// one BatchFSWriter transaction and emits a completion marker output.
func (h *unixfsWriteFilesHandler) Execute(ctx context.Context) error {
	// Resolve the target UnixFS object key and optional keyed path stem.
	objKey, err := h.resolveObjectKey()
	if err != nil {
		return err
	}
	actKey, err := readActivationKey(ctx, h.handle, h.inputs)
	if err != nil {
		return err
	}

	// Look up the target UnixFS type and open one BatchFSWriter for all outputs.
	fsType, _, err := unixfs_world.LookupFsType(ctx, h.ws, objKey)
	if err != nil {
		return errors.Wrap(err, "lookup target unixfs type")
	}
	bw := unixfs_world.NewBatchFSWriter(h.ws, objKey, fsType, "")
	defer bw.Release()

	// Stage every parent directory and output file in deterministic path order.
	ts := h.handle.GetTimestamp().AsTime()
	addedDirs := make(map[string]bool)
	for _, rawTemplate := range slices.Sorted(maps.Keys(h.conf.Files)) {
		relPath := expandWritePathTemplate(rawTemplate, actKey)
		if relPath == "" {
			return errors.Errorf("invalid output path %q", rawTemplate)
		}
		data, err := readBlobInput(ctx, h.handle, h.inputs, h.conf.Files[rawTemplate])
		if err != nil {
			return err
		}
		dir, base := path.Split(relPath)
		var parent []string
		if trimmed := strings.Trim(dir, "/"); trimmed != "" {
			parent = strings.Split(trimmed, "/")
			for i := range parent {
				dirKey := strings.Join(parent[:i+1], "/")
				if addedDirs[dirKey] {
					continue
				}
				addedDirs[dirKey] = true
				if err := bw.AddDir(ctx, parent[:i], parent[i], 0o755, ts); err != nil {
					return errors.Wrapf(err, "add dir %q", dirKey)
				}
			}
		}
		if err := bw.AddFile(
			ctx,
			parent,
			base,
			unixfs.NewFSCursorNodeType_File(),
			int64(len(data)),
			bytes.NewReader(data),
			0o644,
			ts,
		); err != nil {
			return errors.Wrapf(err, "add file %q", relPath)
		}
	}

	// Commit all output files atomically in one World transaction.
	if err := bw.Commit(ctx); err != nil {
		return errors.Wrap(err, "commit unixfs-write-files batch")
	}

	// Emit a small completion marker blob on the configured output port.
	var markerRef *block.BlockRef
	if err := h.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Store the completion marker bytes in a standalone blob block.
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		if _, err := blob.BuildBlobWithBytes(ctx, []byte("ok"), bcs); err != nil {
			return err
		}
		var werr error
		markerRef, _, werr = btx.Write(ctx, true)
		return werr
	}); err != nil {
		return err
	}
	return h.handle.SetOutputs(ctx, forge_value.ValueSlice{
		forge_value.NewValueWithBlockRef(h.conf.Output, markerRef),
	}, true)
}

// resolveObjectKey returns the target UnixFS object key from config or TargetInput.
func (h *unixfsWriteFilesHandler) resolveObjectKey() (string, error) {
	// Prefer the explicit object_key configured on the Step.
	if key := strings.TrimSpace(h.conf.ObjectKey); key != "" {
		return key, nil
	}
	targetInput := strings.TrimSpace(h.conf.TargetInput)
	if targetInput == "" {
		return "", errors.New("unixfs-write-files requires object_key or target_input")
	}

	// Fall back to the WorldObjectSnapshot key carried by target_input.
	raw, ok := h.inputs[targetInput]
	if !ok {
		return "", errors.Errorf("missing target input %q", targetInput)
	}
	val, err := forge_target.InputValueToValue(raw)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(val.GetWorldObjectSnapshot().GetKey())
	if key == "" {
		return "", errors.Errorf("target input %q carries no WorldObjectSnapshot key", targetInput)
	}
	return key, nil
}

// expandWritePathTemplate expands optional "{{key}}" and "{{stem}}" placeholders
// for keyed Flowgraph fan-out (for example, "{{stem}}.html").
func expandWritePathTemplate(tpl, actKey string) string {
	// Normalize the activation key and substitute key and stem placeholders.
	cleanKey := cleanExecRelativePath(actKey)
	stem := strings.TrimSuffix(cleanKey, path.Ext(cleanKey))
	expanded := strings.ReplaceAll(tpl, "{{key}}", cleanKey)
	expanded = strings.ReplaceAll(expanded, "{{stem}}", stem)
	return cleanExecRelativePath(expanded)
}

// NewUnixfsWriteFilesHandler constructs a unixfs-write-files space exec handler.
func NewUnixfsWriteFilesHandler(
	_ context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	handle forge_target.ExecControllerHandle,
	inputs forge_target.InputMap,
	configData []byte,
) (Handler, error) {
	conf, err := parseUnixfsWriteFilesConfig(configData)
	if err != nil {
		return nil, err
	}
	return &unixfsWriteFilesHandler{
		ws:     ws,
		handle: handle,
		inputs: inputs,
		conf:   conf,
	}, nil
}

// _ is a type assertion confirming unixfsWriteFilesHandler implements Handler.
var _ Handler = (*unixfsWriteFilesHandler)(nil)
