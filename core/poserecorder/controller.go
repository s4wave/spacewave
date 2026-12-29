// Package core_poserecorder runs pose recorder nodes: each stores the poses
// of a pose track in a timeseries object, one commit window at a time.
package core_poserecorder

import (
	"context"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/timeseries"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/media/track"
	track_client "github.com/s4wave/spacewave/media/track/client"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	s4wave_poserecorder "github.com/s4wave/spacewave/sdk/scene/poserecorder"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeseries "github.com/s4wave/spacewave/sdk/timeseries"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "spacewave/scene/pose-recorder"

const (
	// CommitWindow is how often the recorder commits its samples, so the most
	// a stop or a crash loses.
	CommitWindow = 10 * time.Second
	// retryDelay is how long the recorder waits before subscribing to the
	// pose track again after it ends or fails.
	retryDelay = time.Second
	// poseWindow leaves room for pose deltas behind a keyframe in flight.
	poseWindow = 4
)

// Controller runs one recorder node. It is the only writer of its
// timeseries object: it appends each pose of the connected track and commits
// the window every CommitWindow, until another writer takes the object over.
type Controller struct {
	// le is the logger.
	le *logrus.Entry
	// b is the Session bus reaching the track and the World.
	b bus.Bus
	// conf is the config.
	conf *s4wave_poserecorder.Config
	// engine is the World engine holding the object.
	engine *world.BusEngine
}

// NewController constructs a recorder controller.
func NewController(le *logrus.Entry, b bus.Bus, conf *s4wave_poserecorder.Config) *Controller {
	return &Controller{le: le, b: b, conf: conf, engine: world.NewBusEngine(nil, b, conf.GetEngineId())}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "pose recorder controller")
}

// Execute opens the object, then records the track and commits each window
// until ctx ends, a commit finds another writer, or the track fails to
// decode. The open window is lost when ctx ends.
func (c *Controller) Execute(ctx context.Context) error {
	// Open the object as its writer.
	c.engine.SetContext(ctx)
	position, angle := c.conf.Tolerances()
	conf := timeseries.Config{StatusKey: s4wave_timeseries.StatusKey(), Encoding: encoding(position, angle)}
	store, rec, err := openStore(ctx, c.engine, c.conf.GetObjectKey(), conf)
	if err != nil {
		return err
	}

	// Commit and record together.
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return c.commit(ctx, store) })
	if c.conf.GetInput().SizeVT() != 0 {
		g.Go(func() error { return c.record(ctx, rec) })
	}
	return g.Wait()
}

// openStore resumes the writer of the object key, or creates it when it
// does not exist yet, and returns the recorder that appends to it. A resumed
// recorder has marked a gap after the committed history, since the samples
// of the window open when the last writer stopped are lost.
func openStore(ctx context.Context, eng world.Engine, key string, conf timeseries.Config) (*timeseries.Store, *recorder, error) {
	// Read or create the object in one write transaction.
	var store *timeseries.Store
	var rec *recorder
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, wtx world.WorldState) error {
		// Create the object with the default retention when it is missing.
		found, err := wtx.HasObject(ctx, key)
		if err != nil {
			return err
		}
		if !found {
			conf.Retention = s4wave_timeseries.DefaultRetention
			store = timeseries.NewStore(key, conf)
			rec = newRecorder(store)
			return s4wave_timeseries.Create(ctx, wtx, key, &s4wave_timeseries.TimeSeriesMeta{})
		}

		// Resume after the committed series, samples and status.
		return s4wave_timeseries.Access(ctx, wtx, key, func(kv kvtx.Tx) error {
			// Keep the retention the object's meta sets.
			meta, err := s4wave_timeseries.ReadMeta(ctx, kv)
			if err != nil {
				return err
			}
			conf.Retention = meta.Retention()
			reader := timeseries.NewReader(kv)
			store, err = timeseries.ResumeStore(ctx, reader, key, conf)
			if err != nil {
				return err
			}
			rec = newRecorder(store)
			return rec.resume(ctx, reader)
		})
	})
	if err != nil {
		return nil, nil, errors.Wrapf(err, "open timeseries %q", key)
	}
	return store, rec, nil
}

// commit writes the store's window with a fresh status every CommitWindow. A
// failed commit keeps the window for the next one. It returns
// timeseries.ErrStoodDown once another writer has taken the object over.
func (c *Controller) commit(ctx context.Context, store *timeseries.Store) error {
	//gostyle:timer deadline
	ticker := time.NewTicker(CommitWindow)
	defer ticker.Stop()
	for {
		if err := store.WaitTick(ctx, ticker.C); err != nil {
			return err
		}
		status := &s4wave_timeseries.TimeSeriesStatus{
			DevicePeerId:   c.conf.GetLocalPeerId(),
			CommitWindowMs: uint32(CommitWindow.Milliseconds()), //nolint:gosec // the window is ten seconds.
			LastCommitMs:   time.Now().UnixMilli(),
		}
		data, err := status.MarshalVT()
		if err != nil {
			return err
		}
		store.SetStatus(data)
		stats, err := timeseries.CommitStores(ctx, c.engine, store)
		if err != nil {
			c.le.WithError(err).Warn("commit poses failed, retrying next window")
			continue
		}
		c.le.WithField("samples", stats.Samples).WithField("bytes", stats.Bytes).Debug("committed poses")
	}
}

// record subscribes to the pose track and appends its poses, subscribing
// again after the track ends or fails.
func (c *Controller) record(ctx context.Context, rec *recorder) error {
	// Address the pose track.
	in := c.conf.GetInput()
	local, err := peer.IDB58Decode(c.conf.GetLocalPeerId())
	if err != nil {
		return err
	}
	remote, err := peer.IDB58Decode(in.GetRemotePeerId())
	if err != nil {
		return err
	}

	// Hold one subscription at a time, each with its own view.
	for {
		var view posetrack.View
		err := track_client.Subscribe(ctx, c.b, local, remote, protocol.ID(in.GetProtocolId()), poseWindow,
			func(stream.Stream) error { return nil },
			func(packet *track.Packet) error {
				poses, estimates, err := view.ApplyUnit(packet)
				if err != nil {
					return err
				}
				return rec.applyUnit(poses, estimates)
			})
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := rec.end(); err != nil {
			return err
		}
		c.le.WithError(err).Debug("pose track ended, subscribing again")
		timer := time.NewTimer(retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return context.Cause(ctx)
		case <-timer.C:
		}
	}
}

// HandleDirective handles no directives.
func (c *Controller) HandleDirective(context.Context, directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases the controller.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
