package s4wave_timeseries

import (
	"context"
	"math"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/timeseries"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/world"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

// Resource serves one timeseries object through a granted World state. It
// holds no state between calls.
type Resource struct {
	// ws is the granted World state.
	ws world.WorldState
	// engine opens a fresh read for each watch step, or is nil to read ws.
	engine world.Engine
	// key is the object's key.
	key string
	// mux serves the Resource's services.
	mux srpc.Mux
}

// NewResource constructs a Resource for the object at key.
func NewResource(ws world.WorldState, engine world.Engine, key string) *Resource {
	r := &Resource{ws: ws, engine: engine, key: key}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterTimeSeriesResourceService(mux, r)
	})
	return r
}

// GetMux returns the Resource's invoker.
func (r *Resource) GetMux() srpc.Mux {
	return r.mux
}

// WatchSegments sends the selected series' stored segments from the
// request's min time, then the segments each later commit stores. Each step
// reads one World state, and the next waits for a change to the object.
func (r *Resource) WatchSegments(req *WatchSegmentsRequest, strm SRPCTimeSeriesResourceService_WatchSegmentsStream) error {
	ctx := strm.Context()
	w := &segmentWatch{match: req.GetMatch(), from: req.GetMinTime(), selected: make(map[uint64]bool)}
	for first := true; ; first = false {
		// Read what was stored since the last step, recording the read.
		ws, release, err := r.readState(ctx)
		if err != nil {
			return err
		}
		seqno, err := ws.GetSeqno(ctx)
		if err != nil {
			release()
			return err
		}
		reads := world.NewReadSet()
		resp := &WatchSegmentsResponse{}
		err = Access(ctx, reads.Track(ws), r.key, func(kv kvtx.Tx) error {
			return w.read(ctx, kv, resp)
		})
		release()
		if err != nil {
			return err
		}

		// Send the first step and each that stored something.
		if first || len(resp.GetSegments()) != 0 || len(resp.GetSeries()) != 0 {
			if err := strm.Send(resp); err != nil {
				return err
			}
		}
		if _, err := reads.WaitChange(ctx, r.ws, seqno); err != nil {
			return err
		}
	}
}

// readState opens a fresh read of the World, or returns the granted state
// when it is a snapshot or there is no engine.
func (r *Resource) readState(ctx context.Context) (world.WorldState, func(), error) {
	if r.ws.GetReadOnly() || r.engine == nil {
		return r.ws, func() {}, nil
	}
	read, err := r.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	return read, read.Discard, nil
}

// segmentWatch is one WatchSegments call's position: the series it selects
// and the first time it has not sent.
type segmentWatch struct {
	// match are the labels a selected series has.
	match []*timeseries.Label
	// from is the first time not sent; segments ending at or after it are new.
	from int64
	// named is the number of series the table had at the last step.
	named uint64
	// selected holds the numbers of the selected series.
	selected map[uint64]bool
}

// read fills resp with the series named and the segments stored since the
// last step, and moves the watch past them.
func (w *segmentWatch) read(ctx context.Context, kv kvtx.Tx, resp *WatchSegmentsResponse) error {
	// Read the status and where the stored history ends.
	reader := timeseries.NewReader(kv)
	status, err := ReadStatus(ctx, kv)
	if err != nil {
		return err
	}
	resp.Status = status
	through, ok, err := reader.LastSegmentMaxTime(ctx)
	if err != nil || !ok {
		return err
	}
	resp.Through = through

	// Select the series added to the table since the last step.
	err = reader.ForEachSeries(ctx, w.named, func(num uint64, set *timeseries.LabelSet) error {
		if w.selects(set) {
			w.selected[num] = true
			resp.Series = append(resp.Series, &NamedSeries{Series: num, Labels: set})
		}
		w.named = num + 1
		return nil
	})
	if err != nil {
		return err
	}

	// Send each segment ending past the last step, holding only the
	// selected series.
	err = reader.ForEachSegment(ctx, w.from, math.MaxInt64, func(seg *timeseries.Segment) error {
		kept := seg.GetSeries()[:0]
		for _, s := range seg.GetSeries() {
			if w.selected[s.GetSeries()] {
				kept = append(kept, s)
			}
		}
		if len(kept) != 0 {
			seg.Series = kept
			resp.Segments = append(resp.Segments, seg)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if through >= w.from && through != math.MaxInt64 {
		w.from = through + 1
	}
	return nil
}

// selects reports whether a series with the stored label set has every
// label the watch matches.
func (w *segmentWatch) selects(set *timeseries.LabelSet) bool {
	for _, l := range w.match {
		if labelValue(set, l.GetName()) != l.GetValue() {
			return false
		}
	}
	return true
}

// labelValue returns the value of the label name in set, or "" when set lacks
// it, as a Prometheus label set reads a missing label.
func labelValue(set *timeseries.LabelSet, name string) string {
	for _, l := range set.GetLabels() {
		if l.GetName() == name {
			return l.GetValue()
		}
	}
	return ""
}

// _ is a type assertion.
var _ SRPCTimeSeriesResourceServiceServer = (*Resource)(nil)
