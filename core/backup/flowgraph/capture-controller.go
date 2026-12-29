package backup_flowgraph

import (
	"cmp"
	"context"
	"math"
	"strings"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	"github.com/sirupsen/logrus"
)

// captureControllerVersion is the version reported by CaptureController.
var captureControllerVersion = controller.MustParseVersion("0.0.1")

// CaptureController implements forge_target.ExecController for the standing
// Mac backup Flowgraph capture Step.
type CaptureController struct {
	// le is the controller logger.
	le *logrus.Entry
	// engine is the Personal Backup Space World engine.
	engine world.Engine
	// executor runs single-flight backup passes and builds ScheduleStatus updates.
	executor *CaptureExecutor
	// conf configures the target MachineProfile and ScheduleStatus object keys.
	conf *CaptureConfig

	// ws is the WorldState resolved during InitForgeExecController.
	ws world.WorldState
	// handle is the Forge execution controller handle.
	handle forge_target.ExecControllerHandle
	// activationCtx identifies the owning Flowgraph run and activation Task.
	activationCtx *s4wave_flowgraph.FlowgraphActivationContext
}

// NewCaptureController constructs a CaptureController for one Forge Task execution.
func NewCaptureController(
	le *logrus.Entry,
	engine world.Engine,
	executor *CaptureExecutor,
	conf *CaptureConfig,
) *CaptureController {
	return &CaptureController{
		le:       le,
		engine:   engine,
		executor: executor,
		conf:     conf,
	}
}

// GetControllerInfo returns metadata identifying the backup capture controller.
func (c *CaptureController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		CaptureControllerConfigID,
		captureControllerVersion,
		"Mac backup Flowgraph capture Step controller",
	)
}

// HandleDirective handles no bus directives.
func (c *CaptureController) HandleDirective(_ context.Context, _ directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// InitForgeExecController stores the Forge handle, optional WorldState input,
// and Flowgraph activation context before Execute runs.
func (c *CaptureController) InitForgeExecController(
	ctx context.Context,
	inputVals forge_target.InputMap,
	handle forge_target.ExecControllerHandle,
) error {
	// Bind the Forge execution handle and resolve any optional world input.
	c.handle = handle
	if rawWorld, ok := inputVals["world"]; ok && rawWorld != nil {
		ws, err := forge_target.InputValueToWorldState(rawWorld)
		if err != nil {
			return errors.Wrap(err, "resolve world input")
		}
		c.ws = ws
	} else if c.engine != nil {
		c.ws = world.NewEngineWorldState(c.engine, false)
	}

	// Read the Flowgraph activation context when running inside a Flowgraph run.
	if _, hasCtx := inputVals[s4wave_flowgraph.ActivationContextInputName]; hasCtx {
		actCtx, err := flowgraph_run.ReadActivationContext(ctx, inputVals, handle)
		if err != nil {
			return errors.Wrap(err, "read flowgraph activation context")
		}
		c.activationCtx = actCtx
	}
	return nil
}

// Execute runs one Mac backup pass, acknowledges overlapping timer ticks that
// arrived in the activation inbox while the pass ran, and publishes the updated
// Protobuf ScheduleStatus block on the chosen output port.
func (c *CaptureController) Execute(ctx context.Context) error {
	// Require executor and Forge handle before resolving optional config keys.
	if c.executor == nil {
		return ErrRunnerRequired
	}
	if c.handle == nil {
		return errors.New("backup flowgraph: forge exec handle is required")
	}

	// Resolve profile and status object keys with a nil-safe conf guard and read tick EventId.
	var rawProfileKey, rawStatusKey string
	if c.conf != nil {
		rawProfileKey = c.conf.ProfileObjectKey
		rawStatusKey = c.conf.StatusObjectKey
	}
	profileKey := cmp.Or(strings.TrimSpace(rawProfileKey), s4wave_backup.DefaultMachineProfileKey)
	statusKey := cmp.Or(strings.TrimSpace(rawStatusKey), DefaultStatusObjectKey)
	tickID, err := c.readTriggerTickID(ctx)
	if err != nil {
		return err
	}

	// Execute the single-flight backup pass and produce the next ScheduleStatus.
	status, port, err := c.executor.ExecutePass(ctx, c.ws, profileKey, statusKey, tickID)
	if err != nil {
		return err
	}

	// Coalesce any overlapping timer ticks that arrived in this activation inbox while running.
	coalesced, err := c.ackOverlappingInputs(ctx)
	if err != nil {
		return err
	}
	if coalesced > 0 {
		status.SkippedOverlappingPasses += coalesced
	}

	// Log the pass outcome to the Forge execution log.
	if port == FailedPortName {
		if logErr := c.handle.WriteLog(ctx, "error", "backup pass failed: "+status.GetLastError()); logErr != nil {
			return logErr
		}
	} else {
		if logErr := c.handle.WriteLog(ctx, "info", "backup snapshot sealed: "+status.GetLastSnapshotKey()); logErr != nil {
			return logErr
		}
	}

	// Store the Protobuf ScheduleStatus block in Forge stage storage and publish it on port.
	var root *block.BlockRef
	if err := c.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Write the Protobuf ScheduleStatus block into a fresh stage transaction.
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		bcs.SetBlock(status, true)
		var writeErr error
		root, _, writeErr = btx.Write(ctx, true)
		return writeErr
	}); err != nil {
		return err
	}
	return c.handle.SetOutputs(ctx, forge_value.ValueSlice{
		forge_value.NewValueWithBlockRef(port, root),
	}, true)
}

// Close releases controller state.
func (c *CaptureController) Close() error {
	return nil
}

// readTriggerTickID reads the triggering timer EventId from the standing run
// activation record when available.
func (c *CaptureController) readTriggerTickID(ctx context.Context) (string, error) {
	// Skip lookup when running outside a Flowgraph activation or without an engine.
	if c.activationCtx == nil || c.engine == nil {
		return "", nil
	}

	// Open a short read transaction and look up the standing run object.
	tx, err := c.engine.NewTransaction(ctx, false)
	if err != nil {
		return "", err
	}
	defer tx.Discard()
	obj, found, err := tx.GetObject(ctx, c.activationCtx.GetRunKey())
	if err != nil || !found {
		world.ReleaseObjectState(obj)
		return "", err
	}
	defer world.ReleaseObjectState(obj)

	// Extract the EventId from this activation's input arrival.
	var tickID string
	_, _, err = world.AccessObjectState(ctx, obj, false, func(cursor *block.Cursor) error {
		run, unmarshalErr := s4wave_flowgraph.UnmarshalFlowgraphRun(ctx, cursor)
		if unmarshalErr != nil {
			return unmarshalErr
		}
		for _, act := range run.GetActivations() {
			if act.GetTaskKey() != c.activationCtx.GetActivationId() {
				continue
			}
			for _, in := range act.GetInputs() {
				if ev := in.GetEvent(); ev != nil && ev.GetEventId() != "" {
					tickID = ev.GetEventId()
					return nil
				}
			}
		}
		return nil
	})
	return tickID, err
}

// ackOverlappingInputs drains live inputs queued in this activation inbox while
// the backup pass ran so overlapping timer ticks are coalesced cleanly.
func (c *CaptureController) ackOverlappingInputs(ctx context.Context) (uint64, error) {
	// Skip when not bound to a Flowgraph activation or World engine.
	if c.activationCtx == nil || c.engine == nil {
		return 0, nil
	}
	runKey := c.activationCtx.GetRunKey()
	activationID := c.activationCtx.GetActivationId()
	if runKey == "" || activationID == "" {
		return 0, nil
	}

	// Count and acknowledge every queued inbox item in one World transaction.
	var acked uint64
	err := world.ExecTransaction(ctx, c.engine, true, func(ctx context.Context, tx world.WorldState) error {
		// Read the active inbox length for this activation.
		inboxLen, err := readActivationInboxLen(ctx, tx, runKey, activationID)
		if err != nil {
			return err
		}
		if inboxLen == 0 {
			acked = 0
			return nil
		}

		// Acknowledge all queued inbox inputs so overlapping ticks are coalesced.
		if ackErr := flowgraph_run.AckLiveInputs(ctx, tx, runKey, activationID, math.MaxUint64); ackErr != nil {
			if errors.Is(ackErr, flowgraph_run.ErrActivationEnded) {
				acked = 0
				return nil
			}
			return ackErr
		}
		acked = inboxLen
		return nil
	})
	return acked, err
}

// readActivationInboxLen reads how many live inputs are queued for activationID.
func readActivationInboxLen(ctx context.Context, tx world.WorldState, runKey, activationID string) (uint64, error) {
	// Look up the standing run object and release it before returning.
	obj, found, err := tx.GetObject(ctx, runKey)
	if err != nil || !found {
		world.ReleaseObjectState(obj)
		return 0, err
	}
	defer world.ReleaseObjectState(obj)

	// Decode the run and count queued live inputs for the running activation.
	var inboxLen uint64
	_, _, err = world.AccessObjectState(ctx, obj, false, func(cursor *block.Cursor) error {
		run, unmarshalErr := s4wave_flowgraph.UnmarshalFlowgraphRun(ctx, cursor)
		if unmarshalErr != nil {
			return unmarshalErr
		}
		for _, act := range run.GetActivations() {
			if act.GetTaskKey() == activationID && !act.GetDone() {
				inboxLen = uint64(len(act.GetInbox()))
				break
			}
		}
		return nil
	})
	return inboxLen, err
}

// _ is a type assertion.
var (
	_ controller.Controller       = (*CaptureController)(nil)
	_ forge_target.ExecController = (*CaptureController)(nil)
)
