package provider_spacewave

import (
	"cmp"
	"context"
	"slices"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/db/packfile"
)

// pushedPageLimit bounds the pushed pages waiting for the pull routine. A full
// queue drops its oldest page; the gap that leaves is filled by a pull.
const pushedPageLimit = 16

// pushedPage is a catalog page a bstore_nonce event carried: every entry and
// replacement event in (since, page.LatestSequence].
type pushedPage struct {
	// since is the cursor the page starts after.
	since uint64
	// page is the catalog page.
	page *packfile.PullResponse
}

// catalogPush reports whether this store applies pushed catalog pages, and its
// hosts gate state visibility on catalog_sequence.
func (s *syncController) catalogPush() bool {
	return s != nil && s.conf.GetCatalogPush()
}

// anchorBootstrap reports whether shared objects on this store may mount from
// a verified config anchor before their content arrives.
func (s *syncController) anchorBootstrap() bool {
	return s != nil && s.conf.GetAnchorBootstrap()
}

// ReceiveBlockStoreNonce handles one bstore_nonce event. With catalog_push it
// queues the event's page for the pull routine. Either way it triggers a pull
// to the nonce, which the routine skips once an applied page reaches it.
// Without catalog_push this is TriggerRemotePull(nonce).
func (s *syncController) ReceiveBlockStoreNonce(ev *api.BlockStoreNonceEventPayload) {
	if page := ev.GetPage(); page.SizeVT() != 0 && s.catalogPush() && !s.skipPull && s.remotePullRoutine != nil {
		s.pullBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if len(s.pushed) == pushedPageLimit {
				s.pushed = s.pushed[1:]
			}
			s.pushed = append(s.pushed, pushedPage{since: ev.GetSince(), page: page})
		})
	}
	s.TriggerRemotePull(ev.GetNonce())
}

// applyPushedPages applies, in order of since, each queued pushed page that
// continues the pull cursor: since <= cursor < through. Sorting lets two pages
// sent concurrently and received out of order both apply. It trims what the
// cursor already covers and moves the cursor to through in the same manifest
// transaction, as one more page of the pull. It drops a stale page (cursor >=
// through), which could otherwise restore a pack a later replacement removed,
// and a page past a gap (cursor < since), which leaves the cursor for the pull
// to advance.
func (s *syncController) applyPushedPages(ctx context.Context) error {
	// Take the queued pages.
	var pages []pushedPage
	s.pullBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		pages, s.pushed = s.pushed, nil
	})
	if len(pages) == 0 {
		return nil
	}
	slices.SortStableFunc(pages, func(a, b pushedPage) int {
		return cmp.Compare(a.since, b.since)
	})

	// Apply each that continues the cursor, serialized with the pull.
	s.pullMtx.Lock()
	defer s.pullMtx.Unlock()
	cursor, err := s.mfst.GetLastPullSequence(ctx)
	if err != nil {
		return err
	}
	for _, p := range pages {
		through := p.page.GetLatestSequence()
		if p.page.GetMore() || p.page.GetRestart() || p.since > cursor || cursor >= through {
			continue
		}
		entries, events := p.page.After(cursor)
		if err := s.applyManifestDelta(ctx, entries, events, through); err != nil {
			return err
		}
		s.reconcileLinked(entries, nil)
		s.compactWaitPull.Store(false)
		s.recordSyncTelemetryRemoteSequence(through)
		s.le.WithField("entries", len(entries)).
			WithField("replacement-events", len(events)).
			WithField("through", through).
			Debug("applied pushed catalog page")
		cursor = through
	}
	return nil
}

// WaitPullSequence waits until the pull cursor reaches seq. It raises the
// wanted sequence once, so the pull routine pulls when no pushed page moves
// the cursor there; later wakeups come from pushed pages and pulls. It returns
// the error of a remote pull that fails while it waits, and at once for a
// store that never pulls.
func (s *syncController) WaitPullSequence(ctx context.Context, seq uint64) error {
	// A store that never pulls has nothing to wait for.
	if s.skipPull || s.remotePullRoutine == nil {
		return nil
	}

	// Note the failed pulls so far, then ask the routine for the sequence.
	var fail uint64
	s.pullBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		fail = s.pullFail
	})
	s.TriggerRemotePull(seq)
	for {
		// Read the cursor after taking the wait channel, so no advance is missed.
		var ch <-chan struct{}
		var err error
		s.pullBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			ch = getWaitCh()
			if s.pullFail != fail {
				err = s.pullErr
			}
		})
		if err != nil {
			return err
		}
		cursor, err := s.LastPullSequence(ctx)
		if err != nil || cursor >= seq {
			return err
		}

		// Wait for the cursor to advance or a pull to fail.
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ch:
		}
	}
}
