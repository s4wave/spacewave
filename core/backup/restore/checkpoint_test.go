package backup_restore

import (
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// TestCheckpointItemsRoundTrip checks that completed items survive a save and a
// load in sorted order without duplicates, and that the encoding implements the
// standard marshaler.
func TestCheckpointItemsRoundTrip(t *testing.T) {
	// Mark items out of order, one of them twice.
	var _ interface{ MarshalJSON() ([]byte, error) } = (*Checkpoint)(nil)
	cp := NewCheckpoint("snap", "space", "machine", "name", "/home", "/displaced", time.Now())
	for _, item := range []string{"c", "a", "b", "a"} {
		cp.MarkItemCompleted(StageDotfiles, item)
	}

	// Save and load the checkpoint.
	path := filepath.Join(t.TempDir(), "checkpoint.json")
	if err := cp.Save(path, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCheckpoint(path)
	if err != nil {
		t.Fatal(err)
	}

	// Find each item, and not one never marked.
	if items := got.Stage(StageDotfiles).CompletedItems; !slices.Equal(items, []string{"a", "b", "c"}) {
		t.Fatalf("completed items %v", items)
	}
	if !got.IsItemCompleted(StageDotfiles, "b") || got.IsItemCompleted(StageDotfiles, "d") {
		t.Fatal("completed items are not found by key")
	}
}

// TestLoadCheckpointSortsItems checks that items a file lists out of order are
// found, so a resumed stage does not repeat them.
func TestLoadCheckpointSortsItems(t *testing.T) {
	cp := &Checkpoint{}
	data := `{"version":1,"snapshot_id":"s","stages":{"` + string(StageDotfiles) + `":{"completed_items":["b","c","a"]}}}`
	if err := cp.UnmarshalJSON([]byte(data)); err != nil {
		t.Fatal(err)
	}
	for _, item := range []string{"a", "b", "c"} {
		if !cp.IsItemCompleted(StageDotfiles, item) {
			t.Errorf("item %q is not completed", item)
		}
	}
}

// BenchmarkMarkItemCompleted measures marking n items of one stage.
func BenchmarkMarkItemCompleted(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				cp := &Checkpoint{}
				for i := range n {
					cp.MarkItemCompleted(StageDotfiles, strconv.Itoa(1000000+i))
				}
			}
		})
	}
}
