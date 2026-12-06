package os_system_controller

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	os_release "github.com/s4wave/spacewave/os/release"
	os_system_stager "github.com/s4wave/spacewave/os/system/stager"
)

// stager serves the release the node binds over one World engine.
type stager struct {
	// ctx ends when the engine stops serving. Every stream ends with it.
	ctx context.Context
	// eng is the World engine holding the release.
	eng world.Engine
	// key is the release's object key.
	key string
	// c holds the revisions the console reports.
	c *Controller
}

// WatchRelease sends the release, and again each time it or its reboot trigger
// changes. A release that cannot be read ends the stream with its error, since
// the console can stage nothing from it. The console retries after its backoff.
func (s *stager) WatchRelease(_ *os_system_stager.WatchReleaseRequest, strm os_system_stager.SRPCStager_WatchReleaseStream) error {
	// End the stream with the engine as well as with the client.
	ctx, cancel := context.WithCancel(strm.Context())
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()

	// Pinned nodes keep their accepted revision and never emit releases.
	if s.c.isPinned() {
		<-ctx.Done()
		return context.Cause(ctx)
	}

	// Watch the release object in the background and fan updates into one
	// channel beside reboot trigger broadcasts.
	type releaseEvent struct {
		rel *os_release.Release
		err error
	}
	updates := make(chan releaseEvent, 1)
	go func() {
		err := watchRelease(ctx, s.eng, s.key, func(r *os_release.Release, err error) error {
			if errors.Is(err, world.ErrObjectNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			select {
			case updates <- releaseEvent{rel: r}:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			return nil
		})
		if err != nil {
			select {
			case updates <- releaseEvent{err: err}:
			case <-ctx.Done():
			}
		}
	}()

	// Emit the latest release whenever either the release or reboot state changes.
	var latest *os_release.Release
	for {
		hold, requested, rebootCh := s.c.rebootState()
		if latest != nil {
			if err := strm.Send(&os_system_stager.WatchReleaseResponse{
				Release:         latest,
				HoldReboot:      hold,
				RebootRequested: requested,
			}); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case ev := <-updates:
			if ev.err != nil {
				return ev.err
			}
			latest = ev.rel
		case <-rebootCh:
		}
	}
}

// RequestReboot releases a staged revision held at Ready to reboot.
func (s *stager) RequestReboot(_ context.Context, _ *os_system_stager.RequestRebootRequest) (*os_system_stager.RequestRebootResponse, error) {
	s.c.requestReboot()
	return &os_system_stager.RequestRebootResponse{}, nil
}

// ReportRevision stores the console's report of the Device's revisions.
func (s *stager) ReportRevision(_ context.Context, r *os_system_stager.Revision) (*os_system_stager.ReportRevisionResponse, error) {
	s.c.setRevision(r)
	return &os_system_stager.ReportRevisionResponse{}, nil
}

// WatchRevision sends the last reported revisions, and again each time a
// report changes them, until the client or the engine stops.
func (s *stager) WatchRevision(_ *os_system_stager.WatchRevisionRequest, strm os_system_stager.SRPCStager_WatchRevisionStream) error {
	// End the stream with the engine as well as with the client.
	ctx, cancel := context.WithCancel(strm.Context())
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()

	// Send each report once it exists.
	for {
		r, changed := s.c.getRevision()
		if r != nil {
			if err := strm.Send(r); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-changed:
		}
	}
}

// watchRelease calls cb with the release at key, and again after each change
// to the object, until ctx ends or cb returns an error. A missing or deleted
// object calls cb with world.ErrObjectNotFound and waits for it to appear.
// The stager sends nothing then, so the Device keeps the image it runs.
func watchRelease(ctx context.Context, eng world.Engine, key string, cb func(*os_release.Release, error) error) error {
	ws := world.NewEngineWorldState(eng, false)
	for {
		// Read the release's root, then the release.
		seen, err := world.GetObjectRoot(ctx, ws, key)
		if err != nil {
			return err
		}
		r, err := os_release.ReadRelease(ctx, ws, key)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := cb(r, err); err != nil {
			return err
		}

		// Wait for the next revision, the deletion or the creation. A change
		// between the two reads above ends this wait at once and sends the
		// same release again, which the console skips.
		if err := world.WaitObjectChange(ctx, ws, seen); err != nil {
			return err
		}
	}
}

// _ is a type assertion
var _ os_system_stager.SRPCStagerServer = (*stager)(nil)
