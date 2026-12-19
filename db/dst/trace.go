package dst

import (
	"io"
	"slices"

	"github.com/aperturerobotics/fastjson"
)

// TraceWriter streams TraceState records as JSON Lines, one object of
// DSTDurability.tla's variables per state, without buffering the trace in
// memory. DSTDurabilityTrace.tla reads the file and checks that each line
// follows from the one before by a step of NextTrace.
type TraceWriter struct {
	w     io.Writer
	arena fastjson.Arena
	buf   []byte
	count int
}

// NewTraceWriter creates a streaming JSONL trace writer backed by w.
// A nil writer produces a no-op writer that still counts emitted states.
func NewTraceWriter(w io.Writer) *TraceWriter {
	return &TraceWriter{w: w}
}

// Count returns the number of trace states emitted so far.
func (tw *TraceWriter) Count() int {
	return tw.count
}

// Emit encodes state using fastjson in deterministic key and set order and
// writes one newline-delimited JSON line to the underlying writer.
func (tw *TraceWriter) Emit(state TraceState) error {
	// Always count emitted states, skipping encoding when no sink is attached.
	tw.count++
	if tw.w == nil {
		return nil
	}

	// Build the scalar fields of the observed state.
	tw.arena.Reset()
	obj := tw.arena.NewObject()
	obj.Set("crashed", tw.boolVal(state.Crashed))
	obj.Set("durable", tw.arena.NewNumberInt(state.Durable))
	obj.Set("gcInFlight", tw.boolVal(state.GCInFlight))
	obj.Set("seq", tw.arena.NewNumberInt(state.Seq))

	// Attach sorted finite-set fields matching DSTDurability.tla variables.
	obj.Set("durableBlocks", tw.intSetVal(state.DurableBlocks))
	obj.Set("live", tw.intSetVal(state.Live))
	obj.Set("mayBePinned", tw.intSetVal(state.MayBePinned))
	obj.Set("mustKeepPinned", tw.intSetVal(state.MustKeepPinned))
	obj.Set("pinned", tw.intSetVal(state.Pinned))
	obj.Set("reclaimed", tw.intSetVal(state.Reclaimed))

	// Serialize into the reusable byte buffer and stream the line to the sink.
	tw.buf = obj.MarshalTo(tw.buf[:0])
	tw.buf = append(tw.buf, '\n')
	_, err := tw.w.Write(tw.buf)
	return err
}

// boolVal returns a fastjson boolean value from the arena.
func (tw *TraceWriter) boolVal(v bool) *fastjson.Value {
	if v {
		return tw.arena.NewTrue()
	}
	return tw.arena.NewFalse()
}

// intSetVal encodes a slice of integer block IDs as a sorted, deduplicated
// JSON array, which DSTDurabilityTrace.tla reads back as a set.
func (tw *TraceWriter) intSetVal(ids []int) *fastjson.Value {
	// Sort and deduplicate a scratch copy so emitted JSON is deterministic.
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)

	// Append each ID in order as a JSON number.
	arr := tw.arena.NewArray()
	for i, id := range sorted {
		arr.SetArrayItem(i, tw.arena.NewNumberInt(id))
	}
	return arr
}
