package loadedplugins

import (
	"slices"

	"github.com/aperturerobotics/util/broadcast"
)

// pluginStatus records the observed running and registration state of one
// desired plugin.
type pluginStatus struct {
	// running reports whether the plugin is currently running.
	running bool
	// terminal reports whether initial capability registration reached a terminal state.
	terminal bool
}

// State tracks demanded Space plugins, their running state, and whether each
// initial capability-registration pass reached a terminal state.
type State struct {
	bcast      broadcast.Broadcast
	desired    []string
	states     map[string]pluginStatus
	reconciled bool
}

// GetAndWaitCh returns running, registration-complete plugin IDs and a channel
// closed when the state changes.
func (s *State) GetAndWaitCh() ([]string, <-chan struct{}) {
	var ids []string
	var ch <-chan struct{}
	s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		ids = s.runningIDsLocked()
		ch = getWaitCh()
	})
	return ids, ch
}

// HasPendingAndWaitCh reports whether desired plugin registration is pending
// and returns a channel closed when the state changes.
func (s *State) HasPendingAndWaitCh() (bool, <-chan struct{}) {
	var pending bool
	var ch <-chan struct{}
	s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		pending = !s.reconciled
		if !pending {
			for _, id := range s.desired {
				if !s.states[id].terminal {
					pending = true
					break
				}
			}
		}
		ch = getWaitCh()
	})
	return pending, ch
}

// Reconcile replaces the desired plugin IDs and marks initial reconciliation
// complete.
func (s *State) Reconcile(ids []string) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Record the new desired plugin set and detect membership changes.
		changed := !s.reconciled || !slices.Equal(s.desired, ids)
		s.reconciled = true
		s.desired = slices.Clone(ids)

		// Rebuild the status index for desired IDs while preserving retained state.
		nextStates := make(map[string]pluginStatus, len(ids))
		for _, id := range ids {
			nextStates[id] = s.states[id]
		}
		for id := range s.states {
			if _, ok := nextStates[id]; !ok {
				changed = true
				break
			}
		}
		s.states = nextStates

		// Wake readiness waiters after any observable reconciliation change.
		if changed {
			broadcast()
		}
	})
}

// SetPluginState atomically records whether a desired plugin is running and
// whether its initial registration reached a terminal complete or failed state.
func (s *State) SetPluginState(id string, running, terminal bool) {
	if id == "" {
		return
	}
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Ignore plugin reports for IDs outside the desired set.
		prev, ok := s.states[id]
		if !ok {
			return
		}
		next := pluginStatus{running: running, terminal: terminal}
		if prev == next {
			return
		}
		s.states[id] = next
		broadcast()
	})
}

// Reset clears desired and observed plugin state.
func (s *State) Reset() {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Skip reset when the desired and observed plugin state is already empty.
		if !s.reconciled && len(s.desired) == 0 && len(s.states) == 0 {
			return
		}
		s.desired = nil
		s.states = nil
		s.reconciled = false
		broadcast()
	})
}

func (s *State) runningIDsLocked() []string {
	ids := make([]string, 0, len(s.desired))
	for _, id := range s.desired {
		st := s.states[id]
		if st.running && st.terminal {
			ids = append(ids, id)
		}
	}
	return ids
}
