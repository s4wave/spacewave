package os_system_controller

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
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
// WatchRelease never mutates shared controller state and sets RebootRequested
// only when the controller's approved root matches the exact release payload
// emitted on this stream.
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
		// rel is the latest release, or nil when the release object was removed.
		rel *os_release.Release
		// removed reports that the bound release object does not exist.
		removed bool
		// err is a fatal read error on the release object.
		err error
	}
	updates := make(chan releaseEvent, 1)
	go func() {
		err := watchRelease(ctx, s.eng, s.key, func(_ uint64, r *os_release.Release, err error) error {
			// Convert missing releases to a removed event and propagate fatal errors.
			ev := releaseEvent{rel: r}
			if errors.Is(err, world.ErrObjectNotFound) {
				ev = releaseEvent{removed: true}
			} else if err != nil {
				return err
			}
			select {
			case updates <- ev:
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
	// Send nothing before a release exists, emit one empty response if an
	// already-advertised release is deleted, and only set RebootRequested when
	// the approved root matches this stream's payload root.
	var latest *os_release.Release
	emitRemoved := false
	for {
		hold, approvedRoot, rebootCh := s.c.rebootState()
		if latest != nil || emitRemoved {
			emitRemoved = false
			latestRoot := releaseRootString(latest)
			requested := latestRoot != "" && approvedRoot == latestRoot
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
			if ev.removed {
				if latest != nil {
					latest = nil
					emitRemoved = true
				}
				continue
			}
			latest = ev.rel
		case <-rebootCh:
		}
	}
}

// RequestReboot releases a specific staged revision held at Ready to reboot.
// It rejects an empty target_root or any target_root that does not match the
// authoritative current release in the World.
func (s *stager) RequestReboot(ctx context.Context, req *os_system_stager.RequestRebootRequest) (*os_system_stager.RequestRebootResponse, error) {
	// Reject an empty candidate root or pinned policy before reading the World.
	target := req.GetTargetRoot()
	if target.GetEmpty() {
		return nil, errors.New("request reboot: target_root is required")
	}
	if s.c.isPinned() {
		return nil, errors.New("request reboot: node reboot policy is pinned")
	}

	// Read the authoritative current release and World seqno from one snapshot.
	var seqno uint64
	var rel *os_release.Release
	var readErr error
	err := world.ExecTransaction(ctx, s.eng, false, func(ctx context.Context, ws world.WorldState) error {
		// Capture the pinned transaction seqno and bound release together.
		var serr error
		seqno, serr = ws.WaitSeqno(ctx, 0)
		if serr != nil {
			return serr
		}
		rel, readErr = os_release.ReadRelease(ctx, ws, s.key)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Refuse when the bound release is missing, untyped, unreadable, or mismatched.
	if errors.Is(readErr, world.ErrObjectNotFound) || errors.Is(readErr, world_types.ErrObjectUntyped) {
		s.c.setAuthoritativeRelease(seqno, "")
		return nil, errors.New("request reboot: no active release")
	}
	if readErr != nil {
		return nil, readErr
	}
	if err := s.c.approveReboot(seqno, releaseRootString(rel), target); err != nil {
		return nil, err
	}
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

// watchRelease calls cb with the World seqno and release at key, and again
// after each change to the object, until ctx ends or cb returns an error. A
// missing or deleted object calls cb with world.ErrObjectNotFound and waits
// for it to appear. The stager sends nothing then, so the Device keeps the
// image it runs.
func watchRelease(ctx context.Context, eng world.Engine, key string, cb func(uint64, *os_release.Release, error) error) error {
	waitWS := world.NewEngineWorldState(eng, false)
	for {
		// Snapshot seqno, object root, and release payload inside one read-only
		// World transaction so a newer release can never be tagged with an older
		// seqno and overwritten by a stale RequestReboot call.
		var seqno uint64
		var seen *world.ObjectRootRef
		var r *os_release.Release
		var readErr error
		err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
			// Read the transaction's pinned seqno, object root, and release together.
			var serr error
			seqno, serr = ws.WaitSeqno(ctx, 0)
			if serr != nil {
				return serr
			}
			seen, serr = world.GetObjectRoot(ctx, ws, key)
			if serr != nil {
				return serr
			}
			r, readErr = os_release.ReadRelease(ctx, ws, key)
			return nil
		})
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}

		// WriteRelease and ObjectSink create the object before committing its
		// os/release type quad; wait for the next World seqno rather than
		// treating the intermediate untyped state as a fatal stream error.
		if errors.Is(readErr, world_types.ErrObjectUntyped) {
			if _, err := waitWS.WaitSeqno(ctx, seqno+1); err != nil {
				return err
			}
			continue
		}
		if err := cb(seqno, r, readErr); err != nil {
			return err
		}

		// Wait for the next revision, the deletion or the creation.
		if err := world.WaitObjectChange(ctx, waitWS, seen); err != nil {
			return err
		}
	}
}

// _ is a type assertion
var _ os_system_stager.SRPCStagerServer = (*stager)(nil)
