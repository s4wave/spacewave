package plugin_host_logs

import "testing"

// TestAppendFollowEventClearsDroppedSlots verifies tail trimming clears dropped
// event pointers in the backing array so old log events can be garbage collected.
func TestAppendFollowEventClearsDroppedSlots(t *testing.T) {
	backing := make([]*StructuredLogEvent, 2, 4)
	backing[0] = &StructuredLogEvent{Sequence: 1, Message: "old-1"}
	backing[1] = &StructuredLogEvent{Sequence: 2, Message: "old-2"}

	v := &View{
		rangeSnapshot: &StructuredLogRange{
			Limit:  2,
			Tail:   true,
			Follow: true,
		},
		state: &StructuredLogState{
			Events: backing,
		},
	}

	if !v.appendFollowEventLocked(&StructuredLogEvent{Sequence: 3, Message: "new-3"}) {
		t.Fatal("expected follow event to be appended")
	}
	if backing[0] != nil {
		t.Fatal("dropped event slot in backing array was not cleared")
	}
	if len(v.state.Events) != 2 || v.state.Events[0].GetSequence() != 2 || v.state.Events[1].GetSequence() != 3 {
		t.Fatalf("unexpected retained events after tail trim: %+v", v.state.Events)
	}
}
