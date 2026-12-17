package unixfs

import (
	"fmt"
	"testing"
)

// TestPathChanges checks which recorded changes make a marked path stale.
func TestPathChanges(t *testing.T) {
	// mark returns a mark at the current generation.
	var pc PathChanges
	mark := func() *PathChangeMark {
		m := &PathChangeMark{}
		m.Set(pc.Gen())
		return m
	}

	// A change to an unrelated path or a sibling sharing a prefix leaves the
	// mark live, and a later check stays live.
	m := mark()
	pc.Record("usr/lib", "usr/bi")
	if m.Changed(&pc, "usr/bin/ls") {
		t.Fatal("unrelated change made usr/bin/ls stale")
	}
	if m.Changed(&pc, "usr/bin/ls") {
		t.Fatal("second check made usr/bin/ls stale")
	}

	// A change to an ancestor makes the path stale for good.
	pc.Record("usr/bin")
	if !m.Changed(&pc, "usr/bin/ls") {
		t.Fatal("ancestor change left usr/bin/ls live")
	}
	pc.Record("tmp")
	if !m.Changed(&pc, "usr/bin/ls") {
		t.Fatal("stale mark became live again")
	}

	// An entry change touches only that entry.
	child, dir := mark(), mark()
	pc.RecordEntry("usr/bin")
	if child.Changed(&pc, "usr/bin/ls") {
		t.Fatal("entry change to usr/bin made usr/bin/ls stale")
	}
	if !dir.Changed(&pc, "usr/bin") {
		t.Fatal("entry change to usr/bin left usr/bin live")
	}

	// A change to the root makes every path stale.
	m = mark()
	pc.Record("")
	if !m.Changed(&pc, "a/b") {
		t.Fatal("root change left a/b live")
	}

	// A mark older than the window is stale even when every remembered change
	// is unrelated.
	m = mark()
	for i := range pathChangeLimit + 1 {
		pc.Record(fmt.Sprintf("other/%d", i))
	}
	if !m.Changed(&pc, "usr/bin/ls") {
		t.Fatal("mark older than the window stayed live")
	}
}
