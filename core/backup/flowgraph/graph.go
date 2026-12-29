package backup_flowgraph

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"time"

	configset "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	s4wave_flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
)

const (
	// DefaultGraphKey is the default Flowgraph object key for automatic Mac backups.
	DefaultGraphKey = "flowgraph/mac-backup"
	// DefaultGraphName is the default display name of the Mac backup Flowgraph.
	DefaultGraphName = "Daily Mac Backup"
	// ScheduleNodeID is the timer EventSource node ID in the backup Flowgraph.
	ScheduleNodeID = "schedule"
	// BackupNodeID is the keyed backup capture Step node ID in the backup Flowgraph.
	BackupNodeID = "backup"
	// StatusNodeID is the ScheduleStatus object-sink node ID in the backup Flowgraph.
	StatusNodeID = "status"
	// TriggerPortName is the activation input port on the backup Step.
	TriggerPortName = "trigger"
	// SucceededPortName is the output port chosen when a backup pass completes.
	SucceededPortName = "succeeded"
	// FailedPortName is the output port chosen when a backup pass fails without crashing the schedule.
	FailedPortName = "failed"
	// StatusPortName is the input port on the ScheduleStatus object sink.
	StatusPortName = "state"
)

// ScheduleGraphOptions configures the standing Mac backup Flowgraph topology.
type ScheduleGraphOptions struct {
	// GraphKey overrides DefaultGraphKey when non-empty.
	GraphKey string
	// GraphName overrides DefaultGraphName when non-empty.
	GraphName string
	// ProfileObjectKey overrides s4wave_backup.DefaultMachineProfileKey when non-empty.
	ProfileObjectKey string
	// StatusObjectKey overrides DefaultStatusObjectKey when non-empty.
	StatusObjectKey string
	// Interval sets an explicit fixed schedule interval. When both Interval and
	// Cron are zero/empty, the timer uses MachineProfile.schedule_interval_seconds
	// or falls back to the 24h daily default.
	Interval time.Duration
	// Cron sets a 5-field UTC cron schedule (mutually exclusive with Interval).
	Cron string
	// FireImmediately causes the initial empty-cursor baseline to emit one tick immediately.
	FireImmediately bool
	// AnchorUnixMs optionally anchors interval boundaries to a UTC Unix millisecond epoch.
	AnchorUnixMs *int64
	// DeviceKey optionally places the backup Step on a specific Device object key.
	DeviceKey string
}

// BuildScheduleGraph constructs the UpdateFlowgraphRequest for a 3-node
// standing Mac backup Flowgraph: schedule (EventSource) -> backup (keyed Step)
// -> status (ObjectSink).
func BuildScheduleGraph(opts ScheduleGraphOptions) (*s4wave_flowgraph.UpdateFlowgraphRequest, error) {
	// Validate and format timer EventSource node parameters.
	profileKey := cmp.Or(strings.TrimSpace(opts.ProfileObjectKey), s4wave_backup.DefaultMachineProfileKey)
	statusKey := cmp.Or(strings.TrimSpace(opts.StatusObjectKey), DefaultStatusObjectKey)
	params, err := buildScheduleParams(opts)
	if err != nil {
		return nil, err
	}
	if _, err := s4wave_flowgraph_timer.ParseSchedule(params, 0); err != nil {
		return nil, err
	}

	// Marshal the backup Step controller configuration.
	cfgBytes, err := NewCaptureConfig(profileKey, statusKey).MarshalJSON()
	if err != nil {
		return nil, errors.Wrap(err, "marshal backup capture config")
	}

	// Assemble the schedule event source, keyed capture Step, status sink, and connections.
	scheduleNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId:     s4wave_flowgraph.EventSourceNodeTypeID,
		ObjectKey:  profileKey,
		Parameters: params,
		Ports: []*s4wave_flowgraph.FlowgraphPort{{
			Name:      s4wave_flowgraph_timer.EventPortName,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    s4wave_flowgraph_timer.ActivationPortTypeID,
		}},
	}
	backupNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_flowgraph.StepNodeTypeID,
		Ports: []*s4wave_flowgraph.FlowgraphPort{
			{
				Name:      TriggerPortName,
				Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
				TypeId:    s4wave_flowgraph_timer.ActivationPortTypeID,
			},
			{
				Name:      SucceededPortName,
				Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
				TypeId:    s4wave_flowgraph_timer.ActivationPortTypeID,
			},
			{
				Name:      FailedPortName,
				Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
				TypeId:    s4wave_flowgraph_timer.ActivationPortTypeID,
			},
		},
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{
			Step: &s4wave_flowgraph.FlowgraphStep{
				Keyed: true,
				Target: &forge_target.Target{
					Inputs: []*forge_target.Input{{
						Name:      TriggerPortName,
						InputType: forge_target.InputType_InputType_ALIAS,
					}},
					Outputs: []*forge_target.Output{
						{
							Name:       SucceededPortName,
							OutputType: forge_target.OutputType_OutputType_EXEC,
							ExecOutput: SucceededPortName,
						},
						{
							Name:       FailedPortName,
							OutputType: forge_target.OutputType_OutputType_EXEC,
							ExecOutput: FailedPortName,
						},
					},
					Exec: &forge_target.Exec{
						Controller: &configset.ControllerConfig{
							Id:     CaptureControllerConfigID,
							Config: cfgBytes,
						},
					},
				},
			},
		},
	}
	statusNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId:    s4wave_flowgraph.ObjectSinkNodeTypeID,
		ObjectKey: statusKey,
		Parameters: map[string]string{
			s4wave_flowgraph.ObjectSinkTypeParameter: ScheduleStatusTypeID,
		},
		Ports: []*s4wave_flowgraph.FlowgraphPort{{
			Name:      StatusPortName,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    s4wave_flowgraph_timer.ActivationPortTypeID,
		}},
	}
	req := &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			ScheduleNodeID: scheduleNode,
			BackupNodeID:   backupNode,
			StatusNodeID:   statusNode,
		},
		SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			"schedule-backup": {
				OutputNode: ScheduleNodeID,
				OutputPort: s4wave_flowgraph_timer.EventPortName,
				InputNode:  BackupNodeID,
				InputPort:  TriggerPortName,
			},
			"backup-succeeded-status": {
				OutputNode: BackupNodeID,
				OutputPort: SucceededPortName,
				InputNode:  StatusNodeID,
				InputPort:  StatusPortName,
			},
			"backup-failed-status": {
				OutputNode: BackupNodeID,
				OutputPort: FailedPortName,
				InputNode:  StatusNodeID,
				InputPort:  StatusPortName,
			},
		},
	}
	if deviceKey := strings.TrimSpace(opts.DeviceKey); deviceKey != "" {
		req.SetPlacements = map[string]*s4wave_flowgraph.FlowgraphPlacements{
			BackupNodeID: {
				Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
					Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
					ObjectKey: deviceKey,
				}},
			},
		}
	} else {
		req.RemovePlacementNodeIds = []string{BackupNodeID}
	}
	return req, nil
}

// EnsureStandingBackupRun idempotently creates or reconciles the standing Mac
// backup Flowgraph and finds or creates its standing FlowgraphRun. On restart,
// an unchanged graph is left untouched so the standing run preserves its pinned
// revision and persisted schedule cursor; when the graph or its placements
// change, the standing run is repinned onto the updated revision while keeping
// its schedule cursor.
func EnsureStandingBackupRun(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	clusterKey string,
	opts ScheduleGraphOptions,
) (string, string, error) {
	// Validate required dependencies and construct the target graph definition.
	if ws == nil {
		return "", "", ErrWorldStateRequired
	}
	if strings.TrimSpace(clusterKey) == "" {
		return "", "", ErrClusterKeyRequired
	}
	graphKey := cmp.Or(strings.TrimSpace(opts.GraphKey), DefaultGraphKey)
	graphName := cmp.Or(strings.TrimSpace(opts.GraphName), DefaultGraphName)
	updateReq, err := BuildScheduleGraph(opts)
	if err != nil {
		return "", "", err
	}

	// Create the Flowgraph object if missing, or update only when nodes, connections, or placements changed.
	existingObj, found, err := ws.GetObject(ctx, graphKey)
	if err != nil {
		world.ReleaseObjectState(existingObj)
		return "", "", err
	}
	graphUpdated := false
	if !found {
		world.ReleaseObjectState(existingObj)
		createOp := &s4wave_flowgraph.CreateFlowgraphOp{
			ObjectKey: graphKey,
			Name:      graphName,
		}
		if _, err := createOp.ApplyWorldOp(ctx, nil, ws, sender); err != nil {
			return "", "", errors.Wrapf(err, "create backup flowgraph %q", graphKey)
		}
		if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, ws, graphKey, updateReq); err != nil {
			return "", "", errors.Wrapf(err, "configure backup flowgraph %q", graphKey)
		}
	} else {
		var existingGraph *s4wave_flowgraph.Flowgraph
		_, _, readErr := world.AccessObjectState(ctx, existingObj, false, func(cursor *block.Cursor) error {
			var err error
			existingGraph, err = s4wave_flowgraph.UnmarshalFlowgraph(ctx, cursor)
			return err
		})
		world.ReleaseObjectState(existingObj)
		if readErr != nil {
			return "", "", errors.Wrapf(readErr, "read backup flowgraph %q", graphKey)
		}
		existingPlacements, placeErr := s4wave_flowgraph.ReadPlacements(ctx, ws, graphKey)
		if placeErr != nil {
			return "", "", errors.Wrapf(placeErr, "read backup flowgraph placements %q", graphKey)
		}
		if !graphMatchesRequest(existingGraph, existingPlacements, updateReq) {
			if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, ws, graphKey, updateReq); err != nil {
				return "", "", errors.Wrapf(err, "update backup flowgraph %q", graphKey)
			}
			graphUpdated = true
		}
	}

	// Find or create the standing run and repin it when an existing graph changed.
	runKey, err := flowgraph_run.StandingRun(ctx, ws, sender, graphKey, clusterKey, nil)
	if err != nil {
		return "", "", errors.Wrapf(err, "ensure standing run for %q", graphKey)
	}
	if graphUpdated {
		if _, err := flowgraph_run.RepinStandingRun(ctx, ws, graphKey); err != nil {
			return "", "", errors.Wrapf(err, "repin standing run for %q", graphKey)
		}
	}
	return graphKey, runKey, nil
}

// buildScheduleParams converts ScheduleGraphOptions into timer EventSource parameters.
func buildScheduleParams(opts ScheduleGraphOptions) (map[string]string, error) {
	// Reject contradictory interval + cron configuration up front.
	cronExpr := strings.TrimSpace(opts.Cron)
	if cronExpr != "" && opts.Interval > 0 {
		return nil, errors.Wrap(s4wave_flowgraph_timer.ErrInvalidSchedule, "cannot set both Interval and Cron")
	}
	if opts.Interval < 0 {
		return nil, errors.Wrapf(s4wave_flowgraph_timer.ErrInvalidSchedule, "negative interval %s", opts.Interval)
	}

	// Populate explicit timer parameters while leaving unset defaults to MachineProfile/24h fallback.
	params := make(map[string]string, 3)
	if cronExpr != "" {
		params[s4wave_flowgraph_timer.ParameterCron] = cronExpr
	} else if opts.Interval > 0 {
		params[s4wave_flowgraph_timer.ParameterInterval] = opts.Interval.String()
	}
	if opts.FireImmediately {
		params[s4wave_flowgraph_timer.ParameterFireImmediately] = "true"
	}
	if opts.AnchorUnixMs != nil {
		params[s4wave_flowgraph_timer.ParameterAnchorUnixMs] = strconv.FormatInt(*opts.AnchorUnixMs, 10)
	}
	if len(params) == 0 {
		return nil, nil
	}
	return params, nil
}

// graphMatchesRequest reports whether existing already has the exact nodes,
// connections, and placements specified by req.
func graphMatchesRequest(
	existing *s4wave_flowgraph.Flowgraph,
	existingPlacements map[string]*s4wave_flowgraph.FlowgraphPlacements,
	req *s4wave_flowgraph.UpdateFlowgraphRequest,
) bool {
	// Compare node, connection, and placement counts before deep equality checks.
	if existing == nil ||
		len(existing.GetNodes()) != len(req.GetSetNodes()) ||
		len(existing.GetConnections()) != len(req.GetSetConnections()) ||
		len(existingPlacements) != len(req.GetSetPlacements()) {
		return false
	}

	// Verify every node, connection, and requested placement matches req.
	for id, wantNode := range req.GetSetNodes() {
		if !existing.GetNodes()[id].EqualVT(wantNode) {
			return false
		}
	}
	for id, wantConn := range req.GetSetConnections() {
		if !existing.GetConnections()[id].EqualVT(wantConn) {
			return false
		}
	}
	for id, wantPlacement := range req.GetSetPlacements() {
		if !existingPlacements[id].EqualVT(wantPlacement) {
			return false
		}
	}
	return true
}
