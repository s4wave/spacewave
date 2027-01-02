// Package plugin_host_logs contains structured plugin log schema types.
package plugin_host_logs

import (
	"errors"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/broadcast"
)

// defaultRetainedEventLimit is the retained event count when unset.
const defaultRetainedEventLimit uint32 = 1000

// Hub owns structured plugin log events for a host process.
type Hub struct {
	bcast broadcast.Broadcast

	now                func() time.Time
	retainedEventLimit uint32
	nextSequence       uint64
	retained           []*StructuredLogEvent

	views           map[*View]struct{}
	followViewCount uint64
}

// HubOption configures a Hub.
type HubOption func(*Hub)

// WithRetainedEventLimit sets the maximum number of retained events.
func WithRetainedEventLimit(limit uint32) HubOption {
	// Store the limit on the hub.
	return func(h *Hub) {
		h.retainedEventLimit = limit
	}
}

// WithClock sets the clock Hub reads when it timestamps an event.
func WithClock(now func() time.Time) HubOption {
	// Store the clock on the hub.
	return func(h *Hub) {
		h.now = now
	}
}

// NewHub constructs a structured log hub.
func NewHub(opts ...HubOption) *Hub {
	// Build the hub with defaults and apply the options.
	h := &Hub{
		now:                time.Now,
		retainedEventLimit: defaultRetainedEventLimit,
		views:              make(map[*View]struct{}),
	}
	for _, opt := range opts {
		opt(h)
	}

	// Fall back to the wall clock when no clock was configured.
	if h.now == nil {
		h.now = time.Now
	}
	return h
}

// Emit appends an event and fills in the metadata Hub assigns.
func (h *Hub) Emit(event *StructuredLogEvent) (*EmitStructuredLogResponse, error) {
	// A nil event is rejected.
	if event == nil {
		return nil, errors.New("structured log event cannot be nil")
	}

	// Take the hub lock for the emit.
	locked := h.bcast.Lock()
	defer locked.Unlock()

	// Assign the sequence number and timestamp of the event.
	h.nextSequence++
	resp := &EmitStructuredLogResponse{Sequence: h.nextSequence, Timestamp: timestamppb.New(h.now())}

	// Copy the event only for an open view to read.
	if len(h.views) != 0 {
		assigned := event.CloneVT()
		assigned.Sequence, assigned.Timestamp = resp.Sequence, resp.Timestamp.CloneVT()
		h.publishLocked(assigned)
	}

	// Publish the change and return the assigned metadata.
	locked.Broadcast()
	return resp, nil
}

// publishLocked retains event, which the hub owns, and marks every following
// view it matches as changed. Caller must hold the Hub lock.
func (h *Hub) publishLocked(event *StructuredLogEvent) {
	// Retain the event, dropping the oldest past the limit.
	if h.retainedEventLimit != 0 {
		h.retained = append(h.retained, event)
		if uint32(len(h.retained)) > h.retainedEventLimit { //nolint:gosec // retained is bounded by the uint32 event limit before this comparison.
			h.retained[0] = nil
			h.retained = h.retained[1:]
		}
	}

	// Mark every following view that matches the event. A view rebuilds its
	// state from the retained events when read, so a burst of events costs it
	// one rebuild. Without retention the view collects the events itself.
	if h.followViewCount == 0 {
		return
	}
	for view := range h.views {
		if !view.rangeSnapshot.GetFollow() || !matchesFilter(event, view.filter) {
			continue
		}
		if h.retainedEventLimit != 0 {
			view.stale = true
		} else if !view.appendFollowEventLocked(event) {
			continue
		}
		view.notifyLocked()
	}
}

// Snapshot returns the current retained state for a filter and range.
func (h *Hub) Snapshot(filter *StructuredLogFilter, rng *StructuredLogRange) *StructuredLogState {
	locked := h.bcast.Lock()
	defer locked.Unlock()

	// Build the state snapshot under the lock.
	return h.buildStateLocked(filter, rng)
}

// OpenView opens a mutable structured-log view.
func (h *Hub) OpenView(filter *StructuredLogFilter, rng *StructuredLogRange) *View {
	// Take the hub lock for the open.
	locked := h.bcast.Lock()
	defer locked.Unlock()

	// Build the view and its initial state.
	view := &View{
		hub:           h,
		filter:        filter.CloneVT(),
		rangeSnapshot: rng.CloneVT(),
		updates:       newViewUpdateSignal(),
	}
	view.rebuildLocked()

	// Register the view and track following views.
	h.views[view] = struct{}{}
	if view.rangeSnapshot.GetFollow() {
		h.followViewCount++
	}
	locked.Broadcast()
	return view
}

// buildStateLocked builds a log state snapshot from the retained events,
// applying the filter and range. Caller must hold the Hub lock.
func (h *Hub) buildStateLocked(filter *StructuredLogFilter, rng *StructuredLogRange) *StructuredLogState {
	// Clone the filter and range for the snapshot.
	filter = filter.CloneVT()
	rng = rng.CloneVT()

	// Collect the retained events matching the filter and range.
	var matches []*StructuredLogEvent
	var skipped uint64
	after := rng.GetAfterSequence()
	for _, event := range h.retained {
		if !matchesFilter(event, filter) {
			continue
		}
		if after != 0 && event.GetSequence() <= after {
			skipped++
			continue
		}
		matches = append(matches, event)
	}

	// Apply the range limit from the head or tail.
	limit := uint64(rng.GetLimit())
	if limit > 0 && uint64(len(matches)) > limit {
		n := int(limit) //nolint:gosec // limit < uint64(len(matches)) <= math.MaxInt.
		if rng.GetTail() {
			skipped += uint64(len(matches) - n) //nolint:gosec // both values are non-negative lengths after the positive limit and len check.
			matches = matches[len(matches)-n:]
		} else {
			matches = matches[:n]
		}
	}

	// Clone the matched events into the returned state.
	events := make([]*StructuredLogEvent, len(matches))
	for i, event := range matches {
		events[i] = event.CloneVT()
	}

	return &StructuredLogState{
		Filter:            filter,
		Range:             rng,
		Events:            events,
		DroppedEventCount: skipped,
	}
}
