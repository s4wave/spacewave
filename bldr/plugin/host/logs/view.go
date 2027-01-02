package plugin_host_logs

import (
	"slices"
	"strings"

	"github.com/aperturerobotics/util/broadcast"
)

// View is an open structured-log view.
type View struct {
	hub *Hub

	filter        *StructuredLogFilter
	rangeSnapshot *StructuredLogRange
	state         *StructuredLogState
	// stale reports that retained events changed what state should hold.
	stale    bool
	updates  *viewUpdateSignal
	released bool
}

// Updates returns a channel signaled when the view state changes.
func (v *View) Updates() <-chan struct{} {
	return v.updates.Updates()
}

// Snapshot returns the view's current state.
func (v *View) Snapshot() *StructuredLogState {
	// Take the hub lock for the read.
	locked := v.hub.bcast.Lock()
	defer locked.Unlock()

	// Rebuild the state when an event changed it since the last read.
	if v.stale {
		v.rebuildLocked()
	}
	return v.state.CloneVT()
}

// rebuildLocked builds the view's state from the retained events. Caller must
// hold the Hub lock.
func (v *View) rebuildLocked() {
	v.state = v.hub.buildStateLocked(v.filter, v.rangeSnapshot)
	v.stale = false
}

// Set updates the view filter and range and returns the new state.
func (v *View) Set(filter *StructuredLogFilter, rng *StructuredLogRange) *StructuredLogState {
	// Take the hub lock for the update.
	locked := v.hub.bcast.Lock()
	defer locked.Unlock()

	// Store the new filter and range.
	wasFollow := v.rangeSnapshot.GetFollow()
	v.filter = filter.CloneVT()
	v.rangeSnapshot = rng.CloneVT()
	isFollow := v.rangeSnapshot.GetFollow()

	// Track the follow view count across the change.
	if !v.released && wasFollow != isFollow {
		if isFollow {
			v.hub.followViewCount++
		} else {
			v.hub.followViewCount--
		}
	}

	// Rebuild the state and notify followers.
	v.rebuildLocked()
	v.notifyLocked()
	locked.Broadcast()
	return v.state.CloneVT()
}

// Release closes the view.
func (v *View) Release() {
	// Take the hub lock for the release.
	locked := v.hub.bcast.Lock()
	defer locked.Unlock()

	// Release an already released view only once.
	if v.released {
		return
	}
	v.released = true

	// Drop the view and its follow count.
	delete(v.hub.views, v)
	if v.rangeSnapshot.GetFollow() {
		v.hub.followViewCount--
	}

	// Keep the released view's last state, since no later event reaches it.
	if v.stale {
		v.rebuildLocked()
	}

	// Drop the retained events when the last view closes.
	if len(v.hub.views) == 0 {
		clear(v.hub.retained)
		v.hub.retained = nil
	}

	// Close the update signal and publish the change.
	v.updates.Close()
	locked.Broadcast()
}

// notifyLocked signals waiting followers. Caller must hold the View lock.
func (v *View) notifyLocked() {
	v.updates.Notify()
}

// viewUpdateSignal is a broadcast-backed change signal for one View.
type viewUpdateSignal struct {
	bcast  broadcast.Broadcast
	ch     chan struct{}
	closed bool
}

// newViewUpdateSignal constructs an empty update signal.
func newViewUpdateSignal() *viewUpdateSignal {
	return &viewUpdateSignal{ch: make(chan struct{}, 1)}
}

// Updates returns the change-notification channel.
func (s *viewUpdateSignal) Updates() <-chan struct{} {
	locked := s.bcast.Lock()
	defer locked.Unlock()

	// Return the channel under the lock.
	return s.ch
}

// Notify signals one waiting follower.
func (s *viewUpdateSignal) Notify() {
	// Take the signal lock for the notification.
	locked := s.bcast.Lock()
	defer locked.Unlock()

	// A closed signal drops notifications.
	if s.closed {
		return
	}

	// Signal without blocking and publish the change.
	select {
	case s.ch <- struct{}{}:
	default:
	}
	locked.Broadcast()
}

// Close closes the signal channel.
func (s *viewUpdateSignal) Close() {
	// Take the signal lock for the close.
	locked := s.bcast.Lock()
	defer locked.Unlock()

	// Close the signal only once.
	if s.closed {
		return
	}
	s.closed = true
	close(s.ch)
	locked.Broadcast()
}

// appendFollowEventLocked appends an event to a following View's state,
// returning false when the event falls outside the follow range. Caller
// must hold the View lock.
func (v *View) appendFollowEventLocked(event *StructuredLogEvent) bool {
	// Events at or before the range start fall outside the follow range.
	if event.GetSequence() <= v.rangeSnapshot.GetAfterSequence() {
		return false
	}

	// Apply the follow limit from the head or tail.
	events := append(v.state.GetEvents(), event.CloneVT())
	limit := uint64(v.rangeSnapshot.GetLimit())
	if limit > 0 && uint64(len(events)) > limit {
		if !v.rangeSnapshot.GetTail() {
			return false
		}
		dropped := len(events) - int(limit)          //nolint:gosec // limit < uint64(len(events)) <= math.MaxInt.
		v.state.DroppedEventCount += uint64(dropped) //nolint:gosec // dropped is the non-negative length removed from the bounded event slice.
		clear(events[:dropped])
		events = events[dropped:]
	}

	// Store the updated events.
	v.state.Events = events
	return true
}

func matchesFilter(event *StructuredLogEvent, filter *StructuredLogFilter) bool {
	// A nil filter matches everything.
	if filter == nil {
		return true
	}

	// Check the plugin, instance, stream, and level filters.
	if pluginIDs := filter.GetPluginIds(); len(pluginIDs) != 0 && !slices.Contains(pluginIDs, event.GetPluginId()) {
		return false
	}
	if instanceKeys := filter.GetInstanceKeys(); len(instanceKeys) != 0 && !slices.Contains(instanceKeys, event.GetInstanceKey()) {
		return false
	}
	if streams := filter.GetStreams(); len(streams) != 0 && !slices.Contains(streams, event.GetStream()) {
		return false
	}
	if minLevel := filter.GetMinLevel(); minLevel != StructuredLogLevel_STRUCTURED_LOG_LEVEL_UNSPECIFIED && event.GetLevel() < minLevel {
		return false
	}

	// Check the field values and the search text.
	for key, value := range filter.GetFields() {
		if event.GetFields()[key] != value {
			return false
		}
	}
	if searchText := strings.ToLower(filter.GetSearchText()); searchText != "" && !eventContains(event, searchText) {
		return false
	}
	return true
}

func eventContains(event *StructuredLogEvent, searchText string) bool {
	// Check the message text.
	if strings.Contains(strings.ToLower(event.GetMessage()), searchText) {
		return true
	}

	// Check each field key and value.
	for key, value := range event.GetFields() {
		if strings.Contains(strings.ToLower(key), searchText) || strings.Contains(strings.ToLower(value), searchText) {
			return true
		}
	}
	return false
}
