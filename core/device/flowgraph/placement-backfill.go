package device_flowgraph

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"golang.org/x/sync/errgroup"
)

// placementBackfillPage is the number of graphs each backfill read lists.
const placementBackfillPage = 64

// backfillPlacementIndex brings every graph's placement index edge to match
// the graph at start and whenever a Device disappears, until ctx ends. A claim
// pass reads only the indexed graphs, so a graph the index misses would never
// be placed. A graph made before the index lacks its edge, and deleting a
// Device drops its placement edges without a Flowgraph write, so the edge of a
// graph pinned to it goes stale. The sweep runs beside the claim passes,
// outside every watched read, and logs the graphs it read and fixed.
func (r *Reconciler) backfillPlacementIndex(ctx context.Context) error {
	// Run the Device watch and the sweeps together, joined by one request slot.
	requests := make(chan struct{}, 1)
	eg, egCtx := errgroup.WithContext(ctx)
	eg.Go(func() error { return r.watchDeviceDeletions(egCtx, requests) })
	eg.Go(func() error { return r.runPlacementSweeps(egCtx, requests) })
	return eg.Wait()
}

// watchDeviceDeletions requests a sweep on its first view, and whenever a
// Device key of the previous view is gone from the next. A later Device adds no
// request: a new Device holds no edge yet.
func (r *Reconciler) watchDeviceDeletions(ctx context.Context, requests chan<- struct{}) error {
	// Follow the Device set through a view.
	var known map[string]struct{}
	err := world.WatchView(ctx, r.engine, func(viewCtx context.Context, ws world.WorldState) error {
		// List the Devices the view reads.
		keys, err := world_types.ListObjectsWithType(viewCtx, ws, s4wave_device.DeviceTypeID)
		if err != nil {
			return err
		}
		next := make(map[string]struct{}, len(keys))
		for _, key := range keys {
			next[key] = struct{}{}
		}

		// Request a sweep on the first view and when a known Device is gone.
		request := known == nil
		for key := range known {
			if _, ok := next[key]; !ok {
				request = true
			}
		}
		known = next
		if request {
			select {
			case requests <- struct{}{}:
			default:
			}
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// runPlacementSweeps sweeps once for each request, retrying a failed sweep
// with a growing backoff until it succeeds. Requests made meanwhile coalesce.
func (r *Reconciler) runPlacementSweeps(ctx context.Context, requests <-chan struct{}) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-requests:
		}

		// Sweep, backing off only while the sweep fails.
		for failures := 0; ; failures++ {
			err := r.sweepPlacementIndex(ctx)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return nil
			}
			r.le.WithError(err).Warn("failed to backfill the flowgraph placement index")
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(min(time.Second<<min(failures, 6), time.Minute)): //gostyle:timer backoff
			}
		}
		if r.onPlacementSweep != nil {
			r.onPlacementSweep()
		}
	}
}

// sweepPlacementIndex reads every Flowgraph in bounded pages and rewrites the
// index edge of each graph that disagrees with its nodes and placements. Each
// fix is its own short write, after the page's read transaction ends.
func (r *Reconciler) sweepPlacementIndex(ctx context.Context) error {
	// Page through the Flowgraphs, noting each whose index edge is wrong.
	started := time.Now()
	var read, fixed int
	var after string
	for {
		page, err := r.readStalePlacementIndex(ctx, after)
		if err != nil {
			return err
		}
		read += page.read
		for _, graphKey := range page.stale {
			err := world.ExecTransaction(ctx, r.engine, true, func(ctx context.Context, ws world.WorldState) error {
				return s4wave_flowgraph.SyncPlacementIndex(ctx, ws, graphKey)
			})
			if err != nil {
				return err
			}
			fixed++
		}
		if !page.more {
			break
		}
		after = page.last
	}
	r.le.Debugf("flowgraph placement index backfill read %d graphs and fixed %d in %s", read, fixed, time.Since(started))
	return nil
}

// placementIndexPage is one page of the backfill's read.
type placementIndexPage struct {
	// stale lists the graphs whose index edge is wrong.
	stale []string
	// read is the number of graphs the page read.
	read int
	// last is the page's last key.
	last string
	// more reports whether more pages follow.
	more bool
}

// readStalePlacementIndex lists one page of Flowgraphs after the key and
// returns those whose index edge disagrees with their nodes and placements.
func (r *Reconciler) readStalePlacementIndex(ctx context.Context, after string) (*placementIndexPage, error) {
	// Read the page in one transaction that ends before any write.
	ws, err := r.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer ws.Discard()
	page := &placementIndexPage{}
	keys, more, err := ws.ListObjectsWithType(ctx, s4wave_flowgraph.FlowgraphTypeID, after, placementBackfillPage)
	if err != nil {
		return nil, err
	}

	// Compare each graph's answer with its edge.
	page.read, page.more = len(keys), more
	for _, graphKey := range keys {
		page.last = graphKey
		state, err := world.LookupObjectBody[s4wave_flowgraph.Flowgraph](ctx, ws, graphKey)
		if errors.Is(err, world.ErrObjectNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		placements, err := s4wave_flowgraph.ReadPlacements(ctx, ws, graphKey)
		if err != nil {
			return nil, err
		}
		edges, err := ws.LookupGraphQuads(ctx, s4wave_flowgraph.PlacementIndexQuad(graphKey), 1)
		if err != nil {
			return nil, err
		}
		if s4wave_flowgraph.WantsPlacement(state, placements) != (len(edges) != 0) {
			page.stale = append(page.stale, graphKey)
		}
	}
	return page, nil
}
