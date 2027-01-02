package forge_lib_sandbox

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// prepareIOMounts materializes declared InputMounts into a temporary host directory,
// allocates a writable temporary host directory for OutputDir when Outputs are declared,
// and returns the bind mounts of both for the Worker to add to the job's own,
// and the temporary directories those binds read and write.
func (c *Controller) prepareIOMounts(ctx context.Context) (
	mounts []*forge_sandbox.Mount,
	outDir string,
	stagedRoots []string,
	release func(),
	err error,
) {
	// Return no mounts when neither input mounts nor outputs are declared.
	inputMounts := c.conf.GetInputMounts()
	hasOutputs := len(c.conf.GetOutputs()) != 0 || len(c.conf.GetOutputTrees()) != 0
	if len(inputMounts) == 0 && !hasOutputs {
		return nil, "", nil, func() {}, nil
	}
	var cleanups []func()
	cleanup := func() {
		for _, cleanup := range slices.Backward(cleanups) {
			cleanup()
		}
	}

	// Materialize each declared input mount read-only in sorted name order.
	if len(inputMounts) > 0 {
		inDir, err := os.MkdirTemp("", "forge-sandbox-in-*")
		if err != nil {
			return nil, "", nil, func() {}, errors.Wrap(err, "create sandbox input mount directory")
		}
		cleanups = append(cleanups, func() { _ = os.RemoveAll(inDir) })
		stagedRoots = append(stagedRoots, inDir)
		names := slices.Sorted(maps.Keys(inputMounts))
		if err := forge_lib_util_inputfs.CheckoutAll(ctx, c.handle, c.inputVals, inDir, names); err != nil {
			cleanup()
			return nil, "", nil, func() {}, errors.Wrap(err, "checkout sandbox input mounts")
		}
		for _, name := range names {
			mounts = append(mounts, &forge_sandbox.Mount{
				Kind:     forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
				Source:   filepath.Join(inDir, name),
				Target:   inputMounts[name],
				ReadOnly: true,
			})
		}
	}

	// Allocate a writable output staging directory when declared outputs are requested.
	if hasOutputs {
		outDir, err = os.MkdirTemp("", "forge-sandbox-out-*")
		if err != nil {
			cleanup()
			return nil, "", nil, func() {}, errors.Wrap(err, "create sandbox output directory")
		}
		cleanups = append(cleanups, func() { _ = os.RemoveAll(outDir) })
		stagedRoots = append(stagedRoots, outDir)
		mounts = append(mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
			Source:   outDir,
			Target:   c.conf.GetOutputDir(),
			ReadOnly: false,
		})
	}
	return mounts, outDir, stagedRoots, cleanup, nil
}

// publishDeclaredOutputs stores declared files and directory trees written under outDir plus a
// structured exit_code value into the Forge Execution's output set. A declared
// file over block.MaxBlockSize fails the execution.
func (c *Controller) publishDeclaredOutputs(ctx context.Context, outDir string, exitCode int) error {
	// Skip when no outputs were declared or no output directory was staged.
	names := c.conf.GetOutputs()
	trees := c.conf.GetOutputTrees()
	if (len(names) == 0 && len(trees) == 0) || outDir == "" {
		return nil
	}

	// Read present non-symlink output files before entering storage access.
	files := make(map[string][]byte, len(names)+1)
	hasExitCode := false
	for _, name := range names {
		if name == "exit_code" {
			hasExitCode = true
		}
		p := filepath.Join(outDir, name)
		info, err := os.Lstat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return errors.Wrapf(err, "stat sandbox output %q", name)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > block.MaxBlockSize {
			return errors.Errorf("sandbox output %q is %d bytes, over the %d byte limit", name, info.Size(), block.MaxBlockSize)
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return errors.Wrapf(readErr, "read sandbox output %q", name)
		}
		files[name] = data
	}
	if !hasExitCode {
		files["exit_code"] = []byte(strconv.Itoa(exitCode))
	}

	// Capture each tree after the runtime has exited. Keep partial results
	// private until every required tree and file has been staged.
	var outVals forge_value.ValueSlice
	if exitCode != 0 {
		// A failed command may leave a partial tree. Only publish diagnostics.
		trees = nil
	}
	for _, name := range slices.Sorted(slices.Values(trees)) {
		dir := filepath.Join(outDir, name)
		ref, err := forge_lib_util_inputfs.StoreOutputTree(ctx, c.handle, dir)
		if err != nil {
			return errors.Wrapf(err, "store sandbox output tree %q", name)
		}
		outVals = append(outVals, forge_value.NewValueWithBlockRef(name, ref))
	}

	// Batch small scalar outputs in one storage access.
	if err := c.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Store each output file in sorted key order so output slices stay deterministic.
		for _, name := range slices.Sorted(maps.Keys(files)) {
			ref, _, putErr := cs.PutBlock(ctx, files[name], nil)
			if putErr != nil {
				return errors.Wrapf(putErr, "store sandbox output %q", name)
			}
			outVals = append(outVals, forge_value.NewValueWithBlockRef(name, ref))
		}
		return nil
	}); err != nil {
		return err
	}
	if len(outVals) == 0 {
		return nil
	}
	return c.handle.SetOutputs(ctx, outVals, true)
}
