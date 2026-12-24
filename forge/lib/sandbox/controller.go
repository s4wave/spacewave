// Package forge_lib_sandbox registers the unified SandboxRuntime Forge
// ExecController backed by forge/runtime admission and CleanupReceipt fencing.
package forge_lib_sandbox

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/sirupsen/logrus"
)

// Version is the version of the sandbox controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the unique controller identifier for the unified sandbox
// Forge ExecController.
const ControllerID = "forge/lib/sandbox"

// Controller implements forge_target.ExecController for unified SandboxSpec
// workloads.
type Controller struct {
	// le reports sandbox lifecycle and cleanup warnings.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus
	// conf configures the sandbox workload.
	conf *Config
	// admission reserves and fences Worker capacity in forge/runtime.
	admission Admission
	// registry supplies the host's SandboxRuntime backend adapters.
	registry *forge_sandbox.Registry
	// consent checks local DevicePolicy before executing a sandbox.
	consent forge_sandbox.PolicyConsent
	// mounts opens what the spec reads from the Space and the Worker's caches. It
	// may be nil.
	mounts forge_sandbox.MountResolver
	// inputVals holds the Execution's resolved inputs.
	inputVals forge_target.InputMap
	// handle writes execution logs, waits, and outputs.
	handle forge_target.ExecControllerHandle
}

// NewController constructs a unified sandbox Forge ExecController.
func NewController(
	le *logrus.Entry,
	b bus.Bus,
	conf *Config,
	admission Admission,
	registry *forge_sandbox.Registry,
	consent forge_sandbox.PolicyConsent,
) *Controller {
	return &Controller{
		le:        le,
		bus:       b,
		conf:      conf,
		admission: admission,
		registry:  registry,
		consent:   consent,
	}
}

// GetControllerInfo returns metadata identifying this controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"unified sandbox execution controller",
	)
}

// InitForgeExecController binds the Execution's inputs and handle and validates
// the sandbox configuration.
func (c *Controller) InitForgeExecController(
	_ context.Context,
	inputVals forge_target.InputMap,
	handle forge_target.ExecControllerHandle,
) error {
	c.inputVals, c.handle = inputVals, handle
	return c.conf.Validate()
}

// Execute selects a backend meeting spec's isolation floor and DevicePolicy
// consent, opens the spec's root and mounts from the Space, resolves any UnixFS
// RootInput cursor lazily from storage, reserves capacity from forge/runtime,
// starts the sandbox, waits for exit or cancellation, and fences capacity release
// behind CleanupReceipt.
func (c *Controller) Execute(ctx context.Context) error {
	// Require initialization, valid config, admission, and a backend registry.
	if c.handle == nil {
		return errors.New("forge sandbox exec controller not initialized")
	}
	if err := c.conf.Validate(); err != nil {
		return err
	}
	if c.admission == nil {
		return errors.New("sandbox runtime admission unavailable")
	}
	if c.registry == nil {
		return errors.New("sandbox runtime registry unavailable")
	}

	// Select a backend meeting isolation_floor, capabilities, and DevicePolicy
	// consent. Selection fails closed without ever downgrading isolation.
	rt, caps, err := c.registry.Select(ctx, c.conf.GetSpec(), c.consent, c.conf.GetSpaceId())
	if err != nil {
		return err
	}

	// Open what the spec reads from the Space, and release it once
	// executeWithRoot has torn the sandbox down.
	resolved := &forge_sandbox.ResolvedMounts{}
	if c.mounts != nil {
		resolved, err = c.mounts.ResolveMounts(ctx, c.conf.GetSpec())
		if err != nil {
			return errors.Wrap(err, "resolve sandbox mounts")
		}
	}
	defer resolved.Release()

	// Run directly when no UnixFS root input is configured.
	rootInput := c.conf.GetRootInput()
	if rootInput == "" {
		return c.executeWithRoot(ctx, rt, caps, resolved, nil)
	}

	// Open the UnixFS root cursor lazily inside AccessStorage so it stays valid
	// until grant.Release completes teardown, then release the cursor cleanly.
	return c.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Resolve the named input to its UnixFS root BlockRef.
		ref, err := c.inputVals.ObjectRef(rootInput)
		if err != nil {
			return errors.Wrapf(err, "resolve sandbox root input %q", rootInput)
		}
		inputCs := cs.Clone()
		inputCs.SetRootRef(ref.GetRootRef())
		rootFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, inputCs, nil)
		defer rootFS.Release()

		// Execute the sandbox with the lazy root cursor; grant.Release finishes
		// before rootFS.Release runs.
		return c.executeWithRoot(ctx, rt, caps, resolved, rootFS)
	})
}

// executeWithRoot reserves capacity, launches rt with resolved and rootCursor,
// waits for exit or cancellation, and releases capacity solely through
// grant.Release. A rootCursor takes the place of a root in resolved.
func (c *Controller) executeWithRoot(
	ctx context.Context,
	rt forge_sandbox.SandboxRuntime,
	caps *forge_sandbox.BackendCapabilities,
	resolved *forge_sandbox.ResolvedMounts,
	rootCursor unixfs.FSCursor,
) (retErr error) {
	// Prepare optional InputMounts and OutputDir bind mounts before reserving capacity.
	mounts, outDir, stagedRoots, cleanupIO, ioErr := c.prepareIOMounts(ctx)
	if ioErr != nil {
		return ioErr
	}
	defer cleanupIO()

	// Stream bounded stdout/stderr batches into Execution.LogEntries during execution
	// so live Buildroot compiler output reaches watchers before the sandbox exits.
	streamer := newSandboxLogStreamer(ctx, c.handle.WriteLog)

	// Reserve Worker capacity and launch under the Worker's drain fence.
	var (
		grant   Reservation
		started *forge_sandbox.StartResult
		err     error
	)
	for {
		grant, err = c.admission.Reserve(ctx, c.handle.GetExecutionObjectKey(), caps.GetBackendId(), c.conf.GetSpec(), c.handle.SetWaiting)
		if err != nil {
			streamer.Close(context.WithoutCancel(ctx))
			return errors.Wrap(err, "reserve sandbox capacity")
		}
		err = grant.Launch(ctx, func(runtimeID string) (*forge_runtime.BackendRuntimeIdentity, error) {
			// Start the selected sandbox runtime under the fenced runtime ID.
			req := &forge_sandbox.StartRequest{
				RuntimeID:            runtimeID,
				ReservationObjectKey: grant.ReservationObjectKey(),
				ExecutionObjectKey:   c.handle.GetExecutionObjectKey(),
				Generation:           grant.Generation(),
				SpaceID:              c.conf.GetSpaceId(),
				Spec:                 c.conf.GetSpec(),
				WorkerMounts:         mounts,
				StagedRoots:          stagedRoots,
				Devices:              grant.Devices(),
				Stdout:               streamer.Writer("info"),
				Stderr:               streamer.Writer("warn"),
			}
			resolved.Apply(req)
			if rootCursor != nil {
				req.RootCursor = rootCursor
			}
			res, startErr := rt.Start(ctx, req)
			if startErr != nil {
				return nil, startErr
			}

			// Record the live handle so executeWithRoot can wait on exit.
			started = res
			return res.Identity, nil
		})
		if !errors.Is(err, forge_runtime.ErrCapacityDraining) {
			break
		}
		if _, relErr := grant.Release(context.WithoutCancel(ctx)); relErr != nil {
			streamer.Close(context.WithoutCancel(ctx))
			return errors.Wrap(relErr, "release drained sandbox capacity")
		}
	}

	// Release through forge/runtime's StopAndRelease as the sole stop-and-credit
	// path, failing closed whenever CleanupReceipt does not confirm stopped.
	release := func() error {
		receipt, relErr := grant.Release(context.WithoutCancel(ctx))
		if relErr != nil {
			return errors.Wrap(relErr, "release sandbox capacity")
		}
		if receipt == nil || !receipt.GetRuntimeStopped() {
			return errors.New("sandbox cleanup did not confirm runtime stopped")
		}
		return nil
	}
	defer func() {
		if grant == nil {
			return
		}
		if relErr := release(); relErr != nil {
			if retErr == nil {
				retErr = relErr
			} else if c.le != nil {
				c.le.WithError(relErr).Warn("release sandbox capacity")
			}
		}
	}()
	if err != nil {
		streamer.Close(context.WithoutCancel(ctx))
		return err
	}

	// Wait for the sandbox workload to exit or for execution cancellation.
	exitCode, output, waitErr := started.Wait(ctx)
	if ctx.Err() != nil {
		streamer.Close(context.WithoutCancel(ctx))
		return context.Canceled
	}
	streamer.Close(ctx)
	if output != "" && streamer.StreamedBytes() == 0 {
		if err := c.handle.WriteLog(ctx, "info", output); err != nil {
			return errors.Wrap(err, "retain sandbox output")
		}
	}

	// Only traverse an output tree once the runtime has confirmed that
	// no workload can replace an entry while the importer is reading it.
	if outDir != "" {
		stopErr := release()
		grant = nil
		if stopErr != nil {
			return stopErr
		}
		if waitErr != nil && exitCode <= 0 {
			return waitErr
		}
	}
	if outErr := c.publishDeclaredOutputs(ctx, outDir, exitCode); outErr != nil {
		return errors.Wrap(outErr, "publish sandbox outputs")
	}
	if exitCode > 0 {
		return errors.Errorf("sandbox exited with status %d", exitCode)
	}
	if waitErr != nil {
		return waitErr
	}
	if exitCode != 0 {
		return errors.Errorf("sandbox exited with status %d", exitCode)
	}
	return nil
}

// HandleDirective handles controllerbus directives (none for ExecController).
func (c *Controller) HandleDirective(_ context.Context, _ directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases controller resources.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var _ forge_target.ExecController = (*Controller)(nil)
