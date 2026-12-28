// Package core_timelinerunner runs standing timeline-runner Flowgraph nodes:
// each owns one TimelineRun state machine, serves TimelineRunService SRPC on
// its "run" stream port, persists durable hold/run checkpoints in the World,
// and serves track/clock synchronization probes on its "clock" port.
package core_timelinerunner

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/protocol"
	stream_srpc_server "github.com/s4wave/spacewave/net/stream/srpc/server"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "spacewave/timeline/runner"

// Controller runs one standing timeline-runner Flowgraph node. It owns the
// TimelineRun outside any browser tab, watches the controlled Timeline object
// for edits while stopped or simulating, persists durable hold/run checkpoints
// in the World, serves TimelineRunService on the run stream port, and serves
// track/clock RTT probes on the clock port.
type Controller struct {
	// le is the logger.
	le *logrus.Entry
	// b is the Session bus serving streams and reaching the World.
	b bus.Bus
	// conf is the compiled timeline-runner node config.
	conf *s4wave_timeline_runner.Config
	// engine is the World engine holding the controlled Timeline object.
	engine *world.BusEngine
	// service owns the TimelineRun state machine, control lease, and watchers.
	service *s4wave_timeline_runner.RunService
}

// NewController constructs a standing timeline-runner controller backed by a
// WorldCheckpointStore for restart recovery.
func NewController(
	le *logrus.Entry,
	b bus.Bus,
	conf *s4wave_timeline_runner.Config,
	opts ...s4wave_timeline_runner.RunServiceOption,
) *Controller {
	// Wire the World engine, durable checkpoint store, and default lease TTL.
	engine := world.NewBusEngine(nil, b, conf.GetEngineId())
	checkpointKey := s4wave_timeline_runner.CheckpointObjectKey(
		conf.GetFlowgraphKey(),
		conf.GetNodeId(),
	)
	serviceOpts := make([]s4wave_timeline_runner.RunServiceOption, 0, len(opts)+3)
	serviceOpts = append(
		serviceOpts,
		s4wave_timeline_runner.WithLeaseTTL(conf.LeaseTTL()),
		s4wave_timeline_runner.WithCheckpointStore(NewWorldCheckpointStore(engine, checkpointKey)),
	)
	if devKey := conf.GetDeviceKey(); devKey != "" {
		serviceOpts = append(serviceOpts, s4wave_timeline_runner.WithDeviceKey(devKey))
	}
	serviceOpts = append(serviceOpts, opts...)
	return &Controller{
		le:      le,
		b:       b,
		conf:    conf,
		engine:  engine,
		service: s4wave_timeline_runner.NewRunService(nil, serviceOpts...),
	}
}

// Service returns the standing RunService owned by this controller.
func (c *Controller) Service() *s4wave_timeline_runner.RunService {
	return c.service
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "standing timeline-runner controller")
}

// Execute loads the controlled Timeline, recovers any persisted hold or
// disarmed checkpoint, serves TimelineRunService on the configured run stream
// protocol, watches Timeline edits, and enforces lease and playhead deadlines.
func (c *Controller) Execute(ctx context.Context) error {
	// Bind the World engine to the controller lifetime and load the Timeline.
	c.engine.SetContext(ctx)
	ws := world.NewEngineWorldState(c.engine, true)
	set, seqno, err := c.readTimeline(ctx)
	if err != nil {
		return err
	}

	// Recover persisted hold or disarmed run state before serving requests.
	if err := c.service.Recover(ctx); err != nil {
		return err
	}

	// Serve TimelineRunService on the node's run stream port when configured.
	if runProto := c.conf.GetRunProtocolId(); runProto != "" {
		release, serveErr := c.serveRunService(ctx, protocol.ID(runProto))
		if serveErr != nil {
			return serveErr
		}
		defer release()
	}

	// Run lease/playhead deadlines and follow World edits concurrently.
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return c.service.RunDeadlines(ctx) })
	g.Go(func() error { return c.watchTimeline(ctx, ws, set, seqno) })
	return g.Wait()
}

// HandleDirective resolves mounted stream handlers for the node's track/clock
// protocol so downstream devices sync against the same service-owned run.
func (c *Controller) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Match only mounted stream directives for this node's clock protocol.
	clockProto := c.conf.GetClockProtocolId()
	if clockProto == "" {
		return nil, nil
	}
	dir, ok := di.GetDirective().(link.HandleMountedStream)
	if !ok || dir.HandleMountedStreamProtocolID() != protocol.ID(clockProto) {
		return nil, nil
	}

	// Publish the clock sync stream handler bound to the standing TimelineRun.
	return directive.Resolvers(directive.NewValueResolver([]link.MountedStreamHandler{
		&clockStreamHandler{le: c.le, service: c.service},
	})), nil
}

// Close releases nothing because Execute owns all child controllers.
func (c *Controller) Close() error {
	return nil
}

// serveRunService attaches an SRPC server for TimelineRunService on runProto
// and returns its release callback.
func (c *Controller) serveRunService(ctx context.Context, runProto protocol.ID) (func(), error) {
	server, err := stream_srpc_server.NewServer(
		c.b,
		c.le,
		c.GetControllerInfo(),
		[]stream_srpc_server.RegisterFn{
			func(mux srpc.Mux) error {
				return s4wave_timeline_runner.SRPCRegisterTimelineRunService(mux, c.service)
			},
		},
		[]protocol.ID{runProto},
		[]string{c.conf.GetLocalPeerId()},
		false,
	)
	if err != nil {
		return nil, err
	}
	return c.b.AddController(ctx, server, nil)
}

// watchTimeline waits for World changes to the controlled Timeline and reloads
// it into the RunService whenever the run is not pinned live.
func (c *Controller) watchTimeline(
	ctx context.Context,
	ws world.WorldState,
	set *world.ReadSet,
	seqno uint64,
) error {
	for {
		if _, err := set.WaitChange(ctx, ws, seqno); err != nil {
			return err
		}
		var err error
		set, seqno, err = c.readTimeline(ctx)
		if err != nil {
			return err
		}
	}
}

// readTimeline reads the controlled Timeline in one read transaction and
// updates c.service.
func (c *Controller) readTimeline(ctx context.Context) (*world.ReadSet, uint64, error) {
	// Open a read transaction and track reads for World change watches.
	tx, err := c.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Discard()
	seqno, err := tx.GetSeqno(ctx)
	if err != nil {
		return nil, 0, err
	}
	set := world.NewReadSet()

	// Read the Timeline block and publish it to the RunService.
	tl, err := s4wave_timeline.ReadTimeline(ctx, set.Track(tx), c.conf.GetTimelineKey())
	if err != nil {
		return nil, 0, err
	}
	c.service.UpdateTimeline(tl)
	return set, seqno, nil
}

// _ is a type assertion.
var _ controller.Controller = (*Controller)(nil)
