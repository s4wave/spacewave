package floodsub

import "time"

// seenMessages remembers message IDs for seenMessageTTL. FloodSub.mtx guards it.
//
// Every ID is remembered for the same time and added at the current time, so
// the queue is ordered by deadline and expiry reads only the expired records.
type seenMessages struct {
	// deadlines maps each remembered ID to when it is forgotten.
	deadlines map[string]time.Time
	// queue holds each addition, oldest first. An ID added again after its
	// deadline has two records, and only the later one names its deadline.
	queue []seenMessage
}

// seenMessage is one addition to seenMessages.
type seenMessage struct {
	id       string
	deadline time.Time
}

// newSeenMessages constructs an empty set.
func newSeenMessages() seenMessages {
	return seenMessages{deadlines: make(map[string]time.Time)}
}

// has reports whether id is remembered at now.
func (s *seenMessages) has(id string, now time.Time) bool {
	deadline, ok := s.deadlines[id]
	return ok && deadline.After(now)
}

// add remembers id from now and reports whether it was new.
func (s *seenMessages) add(id string, now time.Time) bool {
	// Keep the deadline of an ID still remembered.
	if s.has(id, now) {
		return false
	}

	// Remember the ID, queued behind every earlier deadline.
	deadline := now.Add(seenMessageTTL)
	s.deadlines[id] = deadline
	s.queue = append(s.queue, seenMessage{id: id, deadline: deadline})
	return true
}

// expire forgets the IDs whose deadline passed and returns the next deadline,
// or zero when none is remembered.
func (s *seenMessages) expire(now time.Time) time.Time {
	// Drop records from the front of the queue until one is still remembered.
	for len(s.queue) != 0 {
		// Stop at the first record still remembered.
		next := s.queue[0]
		if next.deadline.After(now) {
			return next.deadline
		}

		// Drop the record, and the ID unless a later record renewed it.
		s.queue[0] = seenMessage{}
		s.queue = s.queue[1:]
		if s.deadlines[next.id].Equal(next.deadline) {
			delete(s.deadlines, next.id)
		}
	}

	// Release the drained queue's storage.
	s.queue = nil
	return time.Time{}
}
