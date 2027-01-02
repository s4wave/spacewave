package ncdu

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type memReader struct {
	mu      sync.Mutex
	dirs    map[string][]DirEntry
	errs    map[string]error
	removed []string
}

func (r *memReader) ReadDir(_ context.Context, relPath string) ([]DirEntry, error) {
	// Return any injected error or a copy of the configured directory entries.
	r.mu.Lock()
	defer r.mu.Unlock()
	if err, ok := r.errs[relPath]; ok {
		return nil, err
	}
	return append([]DirEntry(nil), r.dirs[relPath]...), nil
}

func (r *memReader) Remove(_ context.Context, parentPath, name string) error {
	// Record the removal and delete the entry from the in-memory map.
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed = append(r.removed, joinRelPath(parentPath, name))
	entries := r.dirs[parentPath]
	for i, e := range entries {
		if e.Name == name {
			r.dirs[parentPath] = append(entries[:i], entries[i+1:]...)
			break
		}
	}
	return nil
}

func waitScanDone(t *testing.T, m *Model) Snapshot {
	// Poll briefly until the background scan clears the Scanning flag.
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap := m.Snapshot()
		if !snap.Stats.Scanning {
			return snap
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("scan did not complete before deadline")
	return Snapshot{}
}

func TestModelScanSortNavigateAndDelete(t *testing.T) {
	// Build a two-level fake UnixFS tree with an empty directory and an error directory.
	now := time.Now()
	rdr := &memReader{
		dirs: map[string][]DirEntry{
			"": {
				{Name: "small.txt", Size: 512, ModTime: now.Add(-time.Hour)},
				{Name: "assets", IsDir: true, ModTime: now},
				{Name: "empty", IsDir: true, ModTime: now},
				{Name: "broken", IsDir: true, ModTime: now},
			},
			"assets": {
				{Name: "video.mp4", Size: 10 * 1024 * 1024, ModTime: now},
				{Name: "thumb.png", Size: 2 * 1024 * 1024, ModTime: now.Add(-2 * time.Hour)},
			},
			"empty": {},
		},
		errs: map[string]error{
			"broken": errors.New("permission denied"),
		},
	}

	// Scan the tree and verify recursive byte totals, flags, and size ordering.
	m := NewModel(context.Background(), "r2-test/files", "", rdr, nil)
	defer m.Close()
	m.StartScan()
	snap := waitScanDone(t, m)

	wantTotal := uint64(12*1024*1024 + 512)
	if snap.DirTotalBytes != wantTotal {
		t.Fatalf("DirTotalBytes = %d, want %d", snap.DirTotalBytes, wantTotal)
	}
	if snap.Stats.Errors != 1 {
		t.Fatalf("Stats.Errors = %d, want 1", snap.Stats.Errors)
	}
	if len(snap.Rows) != 4 || snap.Rows[0].NameText != "assets/" || snap.Rows[1].NameText != "small.txt" {
		t.Fatalf("unexpected size-sorted rows: %+v", snap.Rows)
	}
	flags := map[string]rune{}
	for _, row := range snap.Rows {
		flags[row.NameText] = row.Flag
	}
	if flags["empty/"] != 'e' || flags["broken/"] != '!' {
		t.Fatalf("unexpected flags: empty=%q broken=%q", flags["empty/"], flags["broken/"])
	}

	// Drill into assets/ and verify the synthetic "/.." row and child ordering.
	m.Enter()
	snap = m.Snapshot()
	if snap.CurrentPath != "/assets" || len(snap.Rows) != 3 || !snap.Rows[0].IsParent {
		t.Fatalf("unexpected assets snapshot: path=%q rows=%d", snap.CurrentPath, len(snap.Rows))
	}
	if snap.Rows[1].NameText != "video.mp4" {
		t.Fatalf("first child = %q, want video.mp4", snap.Rows[1].NameText)
	}

	// Request and confirm deletion of video.mp4 and verify parent totals update.
	m.MoveDown()
	m.RequestDelete()
	if m.Snapshot().State != StateConfirmDelete {
		t.Fatal("expected StateConfirmDelete")
	}
	m.ConfirmDelete(context.Background())
	snap = m.Snapshot()
	if snap.State != StateBrowsing || snap.DirTotalBytes != 2*1024*1024 {
		t.Fatalf("after delete: state=%v dirBytes=%d", snap.State, snap.DirTotalBytes)
	}

	// Return to root and verify root total dropped by the deleted 10 MiB file.
	m.GoUp()
	snap = m.Snapshot()
	if snap.CurrentPath != "/" || snap.DirTotalBytes != 2*1024*1024+512 {
		t.Fatalf("root after delete: path=%q total=%d", snap.CurrentPath, snap.DirTotalBytes)
	}

	// Toggle sort by name ascending and verify alphabetical order.
	m.SetSort(SortName)
	snap = m.Snapshot()
	if snap.Rows[0].NameText != "assets/" || snap.Rows[1].NameText != "broken/" {
		t.Fatalf("name-sorted rows = %q, %q", snap.Rows[0].NameText, snap.Rows[1].NameText)
	}
}

func TestFormatHelpers(t *testing.T) {
	// Verify human-readable size and bar formatting.
	if got := FormatSize(512); got != "512 B" {
		t.Fatalf("FormatSize(512) = %q", got)
	}
	if got := FormatSize(1536); got != "1.5 KiB" {
		t.Fatalf("FormatSize(1536) = %q", got)
	}
	if got := FormatBar(0.5, 10); got != "[#####     ]" {
		t.Fatalf("FormatBar(0.5, 10) = %q", got)
	}
}

// gatedReader holds each listing of a directory until the test lets it pass.
type gatedReader struct {
	*memReader
	// dir is the directory whose listings are held.
	dir string
	// reached receives a value when a listing of dir starts.
	reached chan struct{}
	// pass lets one listing of dir continue.
	pass chan struct{}
}

// ReadDir lists a directory. It waits for pass even when canceled, as a slow
// read does.
func (r *gatedReader) ReadDir(ctx context.Context, relPath string) ([]DirEntry, error) {
	if relPath == r.dir {
		r.reached <- struct{}{}
		<-r.pass
	}
	return r.memReader.ReadDir(ctx, relPath)
}

// newGatedModel returns a model of a 100 byte file and a directory "big" of
// 1000 bytes, whose listing waits for the test.
func newGatedModel(t *testing.T) (*Model, *gatedReader) {
	reader := &gatedReader{
		memReader: &memReader{dirs: map[string][]DirEntry{
			"":        {{Name: "big", IsDir: true}, {Name: "file", Size: 100}},
			"big":     {{Name: "a", Size: 400}, {Name: "sub", IsDir: true}},
			"big/sub": {{Name: "b", Size: 600}},
		}},
		dir:     "big",
		reached: make(chan struct{}, 4),
		pass:    make(chan struct{}, 4),
	}
	m := NewModel(t.Context(), "test", "", reader, nil)
	t.Cleanup(m.Close)
	return m, reader
}

// TestRescanKeepsScanningState checks that a canceled scan which ends late does
// not mark the scan that replaced it as finished.
func TestRescanKeepsScanningState(t *testing.T) {
	// Replace a scan while it lists a directory.
	m, reader := newGatedModel(t)
	m.StartScan()
	<-reader.reached
	m.StartScan()
	<-reader.reached

	// Let one scan go on, which is the canceled one or the new one.
	reader.pass <- struct{}{}
	for range 100 {
		time.Sleep(time.Millisecond)
		snap := m.Snapshot()
		if !snap.Stats.Scanning && snap.Stats.TotalBytes != 1100 {
			t.Fatalf("scan reported finished with %d bytes", snap.Stats.TotalBytes)
		}
	}

	// The new scan finishes with every byte.
	reader.pass <- struct{}{}
	if snap := waitScanDone(t, m); snap.Stats.TotalBytes != 1100 {
		t.Fatalf("total = %d bytes, want 1100", snap.Stats.TotalBytes)
	}
}

// TestDeleteWhileScanning checks that a directory deleted during its scan adds
// nothing to the totals afterwards, and that the view leaves it.
func TestDeleteWhileScanning(t *testing.T) {
	// Hold the scan at the directory and delete it there.
	m, reader := newGatedModel(t)
	m.StartScan()
	<-reader.reached
	m.mu.Lock()
	m.pendingDelete = m.root.Children[0]
	m.current = m.pendingDelete
	m.mu.Unlock()
	m.ConfirmDelete(t.Context())

	// Finish the scan. Only the file remains, in the parent directory.
	reader.pass <- struct{}{}
	snap := waitScanDone(t, m)
	if snap.Stats.TotalBytes != 100 || snap.Stats.TotalItems != 1 || snap.Stats.Errors != 0 {
		t.Fatalf("totals = %d bytes, %d items, %d errors, want 100, 1, 0", snap.Stats.TotalBytes, snap.Stats.TotalItems, snap.Stats.Errors)
	}
	if snap.DirTotalBytes != 100 || len(snap.Rows) != 1 {
		t.Fatalf("view = %d bytes, %d rows, want the parent", snap.DirTotalBytes, len(snap.Rows))
	}
}
