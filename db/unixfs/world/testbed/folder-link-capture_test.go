//go:build unix

package unixfs_world_testbed

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_folder "github.com/s4wave/spacewave/db/unixfs/folder"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// countingVolume wraps a primary block store and counts every block byte
// written into it, including writes performed through stages.
type countingVolume struct {
	// StoreOps is the underlying primary Volume block store.
	block.StoreOps
	// bytes counts total bytes passed to PutBlock, PutBlockBatch, and SetRoots.
	bytes *atomic.Int64
	// puts counts total block puts written into the Volume.
	puts *atomic.Int64
}

// newCountingVolume constructs a countingVolume over an in-memory block store.
func newCountingVolume() *countingVolume {
	return &countingVolume{
		StoreOps: block_mock.NewMockStore(0),
		bytes:    &atomic.Int64{},
		puts:     &atomic.Int64{},
	}
}

// PutBlock counts bytes written into the primary Volume before forwarding.
func (v *countingVolume) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	ref, existed, err := v.StoreOps.PutBlock(ctx, data, opts)
	if err == nil && !existed {
		v.bytes.Add(int64(len(data)))
		v.puts.Add(1)
	}
	return ref, existed, err
}

// PutBlockBatch counts bytes written in a batch into the primary Volume.
func (v *countingVolume) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	existed, err := v.StoreOps.PutBlockBatch(ctx, entries)
	if err == nil {
		for i, entry := range entries {
			if !existed[i] {
				v.bytes.Add(int64(len(entry.Data)))
				v.puts.Add(1)
			}
		}
	}
	return existed, err
}

// SetRoots counts blocks written alongside root updates into the Volume.
func (v *countingVolume) SetRoots(ctx context.Context, blocks []*block.PutBatchEntry, roots []block.NamedRoot) error {
	if err := v.StoreOps.SetRoots(ctx, blocks, roots); err != nil {
		return err
	}
	for _, entry := range blocks {
		v.bytes.Add(int64(len(entry.Data)))
		v.puts.Add(1)
	}
	return nil
}

// BeginReadOperation wraps the scoped primary store with the same counters.
func (v *countingVolume) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	inner, release, err := v.StoreOps.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &countingVolume{StoreOps: inner, bytes: v.bytes, puts: v.puts}, release, nil
}

// OpenStage wraps the staged primary store with the same counters.
func (v *countingVolume) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	staged, release, err := block.OpenStage(ctx, v.StoreOps)
	if err != nil {
		return nil, nil, err
	}
	return &countingVolume{StoreOps: staged, bytes: v.bytes, puts: v.puts}, release, nil
}

// linkedWorldHarness owns a real world_block.Engine backed by a counting
// primary Volume with a FileSegmentStore behind it.
type linkedWorldHarness struct {
	// eng is the World engine holding the Drive object.
	eng *world_block.Engine
	// idx is the SegmentIndex backing fss.
	idx *block_store_filesegment.Index
	// fss serves linked file chunks directly from disk.
	fss *block_store_filesegment.Store
	// vol counts bytes written into the primary Volume.
	vol *countingVolume
	// le is the test logger.
	le *logrus.Entry
}

// newLinkedWorld builds a World engine with FileSegmentStore behind a counting
// primary Volume and initializes the Drive object at key.
func newLinkedWorld(t *testing.T, key string) *linkedWorldHarness {
	t.Helper()

	// Build a space encryption transform and wire FileSegmentStore behind the Volume.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	encConf := &transform_blockenc.Config{
		BlockEnc: blockenc.DefaultBlockEnc,
		Key:      bytes.Repeat([]byte{9}, 32),
	}
	enc, err := transform_blockenc.NewBlockEnc(encConf)
	if err != nil {
		t.Fatal(err)
	}
	tconf, err := block_transform.NewConfig([]config.Config{encConf})
	if err != nil {
		t.Fatal(err)
	}
	xfrm := block_transform.NewTransformerWithSteps([]block_transform.Step{enc})
	idx := block_store_filesegment.NewIndex(store_kvtx_inmem.NewStore(), nil)
	fss := block_store_filesegment.NewStore(idx)
	fss.SetTransformer(xfrm)
	vol := newCountingVolume()
	combined := fss.Behind(vol)

	// Start the World engine and initialize its UnixFS Drive object.
	rootCursor := bucket_lookup.NewCursor(ctx, nil, le, transform_all.BuildFactorySet(), combined, xfrm, nil, nil, tconf)
	eng, err := world_block.NewEngine(ctx, le, rootCursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	ws := world.NewEngineWorldState(eng, true)
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", key, unixfs_world.FSType_FSType_FS_NODE, nil, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	return &linkedWorldHarness{eng: eng, idx: idx, fss: fss, vol: vol, le: le}
}

// openDriveHandle opens a read-only FSHandle rooted at dest inside the Drive.
func (h *linkedWorldHarness) openDriveHandle(t *testing.T, key string, dest []string) *unixfs.FSHandle {
	t.Helper()

	// Open the Drive root from a read transaction and descend to dest.
	ctx := t.Context()
	rtx, err := h.eng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rtx.Discard)
	root, err := unixfs_world.BuildFSFromUnixfsRef(ctx, h.le, rtx, "", &unixfs_world.UnixfsRef{ObjectKey: key}, false, false, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	cur := root
	for _, part := range dest {
		next, err := cur.Lookup(ctx, part)
		cur.Release()
		if err != nil {
			t.Fatalf("lookup %s: %v", part, err)
		}
		cur = next
	}
	t.Cleanup(cur.Release)
	return cur
}

// fillUniquePattern writes deterministic non-repeating bytes so every chunk
// hashes to a unique block and cannot collapse under deduplication.
func fillUniquePattern(dst []byte, fileSeed uint64, offset uint64) {
	for i := 0; i+8 <= len(dst); i += 8 {
		v := (fileSeed << 40) ^ (offset + uint64(i))
		v ^= v >> 30
		v *= 0xbf58476d1ce4e5b9
		v ^= v >> 27
		v *= 0x94d049bb133111eb
		v ^= v >> 31
		binary.LittleEndian.PutUint64(dst[i:i+8], v)
	}
}

// writePatternFile creates a file of totalBytes filled with unique chunks.
func writePatternFile(t *testing.T, path string, fileSeed uint64, totalBytes int64) {
	t.Helper()

	// Stream unique 4 MiB buffers so memory stays bounded for multi-GB files.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4<<20)
	var written int64
	for written < totalBytes {
		n := int(min(int64(len(buf)), totalBytes-written))
		fillUniquePattern(buf[:n], fileSeed, uint64(written))
		if _, err := f.Write(buf[:n]); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		written += int64(n)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestFolderLinkCaptureSymlinksXattrsAndExclusions verifies Phase 1 capture:
// symlinks, non-ephemeral xattrs, transient xattr filtering, backup exclusion,
// unconditional ~/.spacewave refusal, zero xattr syscalls on unchanged
// incremental passes, ctime-triggered metadata updates without re-chunking,
// and exact round-trip restoration.
func TestFolderLinkCaptureSymlinksXattrsAndExclusions(t *testing.T) {
	// Isolate HOME so ~/.spacewave points inside a temporary directory.
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateRoot := filepath.Join(home, ".spacewave")
	if err := os.MkdirAll(filepath.Join(stateRoot, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "p_local_main.s4wave"), []byte("secret-volume"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkToState := filepath.Join(t.TempDir(), "state-link")
	if err := os.Symlink(stateRoot, linkToState); err != nil {
		t.Fatal(err)
	}

	// Verify unconditional refusal of ~/.spacewave, its children, and symlinks to it.
	h := newLinkedWorld(t, objKey)
	for _, forbidden := range []string{stateRoot, filepath.Join(stateRoot, "nested"), linkToState} {
		if _, err := unixfs_folder.NewFolderLink(h.eng, h.idx, objKey, forbidden, []string{"bad"}, false); !errors.Is(err, unixfs_folder.ErrForbiddenFolder) {
			t.Fatalf("NewFolderLink(%s) = %v, want ErrForbiddenFolder", forbidden, err)
		}
	}

	// Populate personal files, permissions, symlinks, special files, and exclusions inside home.
	docsDir := filepath.Join(home, "Documents")
	if err := os.MkdirAll(docsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(docsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	smallPath := filepath.Join(docsDir, "note.txt")
	smallBytes := []byte("important personal note")
	if err := os.WriteFile(smallPath, smallBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(smallPath, 0o600); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(docsDir, "run.sh")
	scriptBytes := []byte("#!/bin/sh\necho ok\n")
	if err := os.WriteFile(scriptPath, scriptBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(scriptPath, 0o755); err != nil {
		t.Fatal(err)
	}
	largePath := filepath.Join(docsDir, "archive.bin")
	writePatternFile(t, largePath, 7, 3<<20)

	// Attach real user.* xattrs when the test filesystem supports them.
	xattrsSupported := unix.Lsetxattr(smallPath, "user.finder.tags", []byte("Blue\n4"), 0) == nil
	if !xattrsSupported {
		t.Fatal("filesystem does not support user.* xattrs on test host")
	}
	if err := unix.Lsetxattr(largePath, "user.finder.tags", []byte("Green\n2"), 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lsetxattr(docsDir, "user.dir.label", []byte("work"), 0); err != nil {
		t.Fatal(err)
	}

	// Create relative, absolute, and dangling symlinks plus a named FIFO.
	if err := os.Symlink("./note.txt", filepath.Join(docsDir, "rel-dot-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../Documents/archive.bin", filepath.Join(docsDir, "rel-parent-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/local/bin/example", filepath.Join(docsDir, "abs-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-target", filepath.Join(docsDir, "dangling-link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(docsDir, "ignored.fifo"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create a backup-excluded directory and file.
	excludedDir := filepath.Join(home, "ExcludedCache")
	if err := os.MkdirAll(excludedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	excludedChild := filepath.Join(excludedDir, "should-never-descend.bin")
	if err := os.WriteFile(excludedChild, []byte("cache"), 0o644); err != nil {
		t.Fatal(err)
	}
	excludedFile := filepath.Join(docsDir, "skip-me.tmp")
	if err := os.WriteFile(excludedFile, []byte("skip"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Wrap ReadDiskXattrs to count calls and inject macOS xattrs on Linux.
	var xattrCalls atomic.Int64
	var excludedChildTouched atomic.Bool
	readXattrs := func(path string) ([]*unixfs_block.FSXattr, bool, error) {
		xattrCalls.Add(1)
		if path == excludedChild {
			excludedChildTouched.Store(true)
		}
		if path == excludedDir || path == excludedFile {
			return []*unixfs_block.FSXattr{{Name: unixfs_block.BackupExcludeXattr, Value: []byte("com.apple.backupd")}}, false, nil
		}
		disk, excluded, err := unixfs_block.ReadDiskXattrs(path)
		if err != nil || excluded {
			return disk, excluded, err
		}
		if path == smallPath {
			disk = append(disk,
				&unixfs_block.FSXattr{Name: "com.apple.quarantine", Value: []byte("q")},
				&unixfs_block.FSXattr{Name: "com.apple.lastuseddate#PS", Value: []byte("d")},
				&unixfs_block.FSXattr{Name: "com.apple.macl", Value: []byte("m")},
				&unixfs_block.FSXattr{Name: "com.apple.FinderInfo", Value: []byte("finder-tag-bytes")},
			)
		}
		return disk, false, nil
	}

	// Capture home in place and verify Volume growth stays far below file bytes.
	dest := []string{"backup", "home"}
	opts := unixfs_folder.FolderLinkOptions{
		IncludeSymlinks:    true,
		IncludeXattrs:      true,
		HonorBackupExclude: true,
		Background:         true,
		ReadXattrs:         readXattrs,
	}
	link, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, home, dest, opts)
	if err != nil {
		t.Fatal(err)
	}
	volBefore := h.vol.bytes.Load()
	if err := link.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	volGrowth := h.vol.bytes.Load() - volBefore
	if volGrowth >= 512<<10 {
		t.Fatalf("primary Volume grew by %d bytes for a 3 MiB in-place tree, want < 512 KiB", volGrowth)
	}
	if excludedChildTouched.Load() {
		t.Fatal("capture descended into directory marked with BackupExcludeXattr")
	}

	// Confirm ~/.spacewave, ExcludedCache, skip-me.tmp, and FIFO were omitted,
	// while transient xattrs were filtered and FinderInfo was preserved.
	driveRoot := h.openDriveHandle(t, objKey, dest)
	for _, absent := range []string{".spacewave", "ExcludedCache"} {
		if _, err := driveRoot.Lookup(ctx, absent); err == nil {
			t.Fatalf("%s was captured into the Drive", absent)
		}
	}
	docsHandle, err := driveRoot.Lookup(ctx, "Documents")
	if err != nil {
		t.Fatal(err)
	}
	defer docsHandle.Release()
	for _, absent := range []string{"skip-me.tmp", "ignored.fifo"} {
		if _, err := docsHandle.Lookup(ctx, absent); err == nil {
			t.Fatalf("Documents/%s was captured into the Drive", absent)
		}
	}
	noteHandle, err := docsHandle.Lookup(ctx, "note.txt")
	if err != nil {
		t.Fatal(err)
	}
	noteXattrs, err := noteHandle.GetXattrs(ctx)
	noteHandle.Release()
	if err != nil {
		t.Fatal(err)
	}
	gotNoteXattrMap := make(map[string]string, len(noteXattrs))
	for _, xa := range noteXattrs {
		gotNoteXattrMap[xa.Name] = string(xa.Value)
	}
	if gotNoteXattrMap["user.finder.tags"] != "Blue\n4" || gotNoteXattrMap["com.apple.FinderInfo"] != "finder-tag-bytes" {
		t.Fatalf("note.txt xattrs = %v, missing retained attributes", gotNoteXattrMap)
	}
	for _, filtered := range []string{"com.apple.quarantine", "com.apple.lastuseddate#PS", "com.apple.macl"} {
		if _, exists := gotNoteXattrMap[filtered]; exists {
			t.Fatalf("transient xattr %s leaked into Drive", filtered)
		}
	}

	// Incremental sync on the unchanged tree must make zero xattr syscalls and zero links.
	xattrCalls.Store(0)
	var secondLinked uint64
	link2, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, home, dest, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := link2.Sync(ctx, func(files, _ uint64) error {
		secondLinked = files
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if secondLinked != 0 || xattrCalls.Load() != 0 {
		t.Fatalf("unchanged incremental sync linked %d entries and made %d xattr calls, want 0 and 0", secondLinked, xattrCalls.Load())
	}

	// Editing an xattr on the 3 MiB file bumps ctime and updates metadata without re-linking bytes.
	if err := unix.Lsetxattr(largePath, "user.finder.tags", []byte("Purple\n5"), 0); err != nil {
		t.Fatal(err)
	}
	xattrCalls.Store(0)
	var thirdBytes uint64
	if err := link2.Sync(ctx, func(_, linkedBytes uint64) error {
		thirdBytes = linkedBytes
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if xattrCalls.Load() != 1 {
		t.Fatalf("single xattr edit triggered %d xattr reads, want 1", xattrCalls.Load())
	}
	if thirdBytes != 0 {
		t.Fatalf("metadata-only xattr edit re-linked %d file bytes, want 0", thirdBytes)
	}

	// Repoint a symlink and verify Sync updates its target.
	if err := os.Remove(filepath.Join(docsDir, "dangling-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("updated-target", filepath.Join(docsDir, "dangling-link")); err != nil {
		t.Fatal(err)
	}
	if err := link2.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}

	// Restore with opt-in xattrs and verbatim symlink targets and verify full fidelity.
	restored := filepath.Join(t.TempDir(), "restored")
	freshDrive := h.openDriveHandle(t, objKey, dest)
	if err := unixfs_sync.SyncWithOptions(ctx, restored, freshDrive, unixfs_sync.DeleteMode_DeleteMode_NONE, nil, unixfs_sync.SyncOptions{
		PreserveXattrs:     true,
		PreserveLinkTarget: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Check restored file contents and exact permission bits.
	gotSmall, err := os.ReadFile(filepath.Join(restored, "Documents", "note.txt"))
	if err != nil || !bytes.Equal(gotSmall, smallBytes) {
		t.Fatalf("restored note.txt mismatch: err=%v", err)
	}
	gotLarge, err := os.ReadFile(filepath.Join(restored, "Documents", "archive.bin"))
	wantLarge, err2 := os.ReadFile(largePath)
	if err != nil || err2 != nil || !bytes.Equal(gotLarge, wantLarge) {
		t.Fatalf("restored archive.bin mismatch: err=%v err2=%v", err, err2)
	}
	if h.fss.Hits.Load() == 0 {
		t.Fatal("restore did not serve linked chunks through FileSegmentStore")
	}
	for rel, wantPerm := range map[string]fs.FileMode{
		"Documents":          0o750,
		"Documents/note.txt": 0o600,
		"Documents/run.sh":   0o755,
	} {
		fi, err := os.Lstat(filepath.Join(restored, rel))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != wantPerm {
			t.Fatalf("%s permissions = %04o, want %04o", rel, fi.Mode().Perm(), wantPerm)
		}
	}

	// Check restored symlinks verbatim without following targets.
	for rel, wantTarget := range map[string]string{
		"Documents/rel-dot-link":    "./note.txt",
		"Documents/rel-parent-link": "../Documents/archive.bin",
		"Documents/abs-link":        "/usr/local/bin/example",
		"Documents/dangling-link":   "updated-target",
	} {
		gotTarget, err := os.Readlink(filepath.Join(restored, rel))
		if err != nil {
			t.Fatalf("Readlink(%s): %v", rel, err)
		}
		if gotTarget != wantTarget {
			t.Fatalf("Readlink(%s) = %q, want %q", rel, gotTarget, wantTarget)
		}
	}

	// Check restored user.* xattrs on files and directories.
	for rel, want := range map[string]struct{ name, val string }{
		"Documents":             {name: "user.dir.label", val: "work"},
		"Documents/note.txt":    {name: "user.finder.tags", val: "Blue\n4"},
		"Documents/archive.bin": {name: "user.finder.tags", val: "Purple\n5"},
	} {
		xas, _, err := unixfs_block.ReadDiskXattrs(filepath.Join(restored, rel))
		if err != nil {
			t.Fatal(err)
		}
		var found string
		for _, xa := range xas {
			if xa.GetName() == want.name {
				found = string(xa.GetValue())
			}
		}
		if found != want.val {
			t.Fatalf("%s xattr %s = %q, want %q", rel, want.name, found, want.val)
		}
	}

	// Confirm default Sync without PreserveXattrs restores no captured xattr. The
	// host may add an ACL to every new file.
	defaultRestored := filepath.Join(t.TempDir(), "default-restored")
	if err := unixfs_sync.Sync(ctx, defaultRestored, freshDrive, unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		t.Fatal(err)
	}
	defaultXas, _, err := unixfs_block.ReadDiskXattrs(filepath.Join(defaultRestored, "Documents", "note.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defaultNode := &unixfs_block.FSNode{Xattrs: defaultXas}
	if defaultNode.GetXattrValue("user.finder.tags") != nil {
		t.Fatalf("default Sync wrote xattrs %v, want no user.finder.tags", defaultXas)
	}
}

// TestFolderLinkMidCopyMutationRetry verifies that a file mutated mid-read
// retries cleanly without corrupting the snapshot, and a continuously changing
// file enters backoff without failing the sync or corrupting prior data.
func TestFolderLinkMidCopyMutationRetry(t *testing.T) {
	// Initialize a folder with a stable baseline file and a multi-MiB target.
	ctx := t.Context()
	h := newLinkedWorld(t, objKey)
	folder := t.TempDir()
	stablePath := filepath.Join(folder, "stable.txt")
	if err := os.WriteFile(stablePath, []byte("stable"), 0o644); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(folder, "mutating.bin")
	v1 := make([]byte, 32<<20)
	fillUniquePattern(v1, 1, 0)
	if err := os.WriteFile(targetPath, v1, 0o644); err != nil {
		t.Fatal(err)
	}
	dest := []string{"retry"}
	opts := unixfs_folder.FolderLinkOptions{IncludeSymlinks: true, IncludeXattrs: true, HonorBackupExclude: true}
	link, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, folder, dest, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := link.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}

	// Mutate targetPath once mid-sync and verify the snapshot stores clean v2 bytes.
	v2 := make([]byte, 32<<20)
	fillUniquePattern(v2, 2, 0)
	stopCh := make(chan struct{})
	mutatorDone := make(chan struct{})
	go func() {
		defer close(mutatorDone)
		select {
		case <-time.After(5 * time.Millisecond):
		case <-stopCh:
			return
		}
		tmp := targetPath + ".next"
		if err := os.WriteFile(tmp, v2, 0o644); err == nil {
			future := time.Now().Add(2 * time.Second)
			_ = os.Chtimes(tmp, future, future)
			_ = os.Rename(tmp, targetPath)
		}
	}()

	// Trigger a re-sync by bumping mtime before LinkFile runs, then wait for v2.
	bump := time.Now().Add(time.Second)
	if err := os.Chtimes(targetPath, bump, bump); err != nil {
		t.Fatal(err)
	}
	if err := link.Sync(ctx, nil); err != nil {
		close(stopCh)
		<-mutatorDone
		t.Fatal(err)
	}
	<-mutatorDone

	// Run a follow-up sync so v2 is settled if the rename landed after sync finished,
	// then restore and verify exact v2 bytes with zero v1/v2 mixing.
	if err := link.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "out")
	if err := unixfs_sync.SyncWithOptions(ctx, restored, h.openDriveHandle(t, objKey, dest), unixfs_sync.DeleteMode_DeleteMode_NONE, nil, unixfs_sync.SyncOptions{PreserveXattrs: true}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(restored, "mutating.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, v2) {
		t.Fatalf("restored mutating.bin did not match v2 cleanly (len=%d)", len(got))
	}

	// Hammer a hot file continuously during Sync and confirm it backs off cleanly.
	hotPath := filepath.Join(folder, "hot.bin")
	hotBuf := make([]byte, 32<<20)
	fillUniquePattern(hotBuf, 3, 0)
	if err := os.WriteFile(hotPath, hotBuf, 0o644); err != nil {
		t.Fatal(err)
	}
	stopHammer := make(chan struct{})
	hammerDone := make(chan struct{})
	go func() {
		defer close(hammerDone)
		tick := time.Now().Add(10 * time.Second)
		for {
			select {
			case <-stopHammer:
				return
			default:
			}
			tick = tick.Add(time.Millisecond)
			_ = os.Chtimes(hotPath, tick, tick)
			time.Sleep(time.Millisecond)
		}
	}()
	if err := link.Sync(ctx, nil); err != nil {
		close(stopHammer)
		<-hammerDone
		t.Fatal(err)
	}
	close(stopHammer)
	<-hammerDone
	changingCount, nextDue := link.Changing()
	if changingCount != 1 || nextDue.IsZero() {
		t.Fatalf("Changing() = (%d, %v), want (1, non-zero)", changingCount, nextDue)
	}
}

// TestFolderLinkIncrementalStatScaling verifies two-size incremental stat
// scaling (1,000 vs 20,000 files) with zero xattr syscalls on unchanged passes.
func TestFolderLinkIncrementalStatScaling(t *testing.T) {
	measure := func(n int) (initial, incremental time.Duration, xattrCalls int64) {
		// Create n files spread across 100 directories.
		ctx := t.Context()
		h := newLinkedWorld(t, objKey)
		dir := t.TempDir()
		const buckets = 100
		for b := range buckets {
			if err := os.MkdirAll(filepath.Join(dir, "d"+strconv.Itoa(b)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		payload := []byte("scale-entry")
		for i := range n {
			p := filepath.Join(dir, "d"+strconv.Itoa(i%buckets), "f"+strconv.Itoa(i))
			if err := os.WriteFile(p, payload, 0o644); err != nil {
				t.Fatal(err)
			}
		}

		// Run initial capture, then measure incremental unchanged sync.
		var calls atomic.Int64
		opts := unixfs_folder.FolderLinkOptions{
			IncludeSymlinks:    true,
			IncludeXattrs:      true,
			HonorBackupExclude: true,
			ReadXattrs: func(path string) ([]*unixfs_block.FSXattr, bool, error) {
				calls.Add(1)
				return unixfs_block.ReadDiskXattrs(path)
			},
		}
		dest := []string{"scale"}
		link, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, dir, dest, opts)
		if err != nil {
			t.Fatal(err)
		}
		startInit := time.Now()
		if err := link.Sync(ctx, nil); err != nil {
			t.Fatal(err)
		}
		initial = time.Since(startInit)

		// Restart link and run unchanged incremental pass.
		calls.Store(0)
		var linked uint64
		link2, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, dir, dest, opts)
		if err != nil {
			t.Fatal(err)
		}
		startInc := time.Now()
		if err := link2.Sync(ctx, func(files, _ uint64) error {
			linked = files
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		incremental = time.Since(startInc)
		if linked != 0 {
			t.Fatalf("n=%d unchanged incremental sync linked %d files, want 0", n, linked)
		}
		return initial, incremental, calls.Load()
	}

	// Compare 1,000 vs 20,000 files and require zero xattr syscalls and linear scaling.
	init1k, inc1k, xattr1k := measure(1000)
	init20k, inc20k, xattr20k := measure(20000)
	t.Logf("1,000 files: initial=%v incremental=%v (%.2f us/file) xattrCalls=%d", init1k, inc1k, float64(inc1k.Microseconds())/1000, xattr1k)
	t.Logf("20,000 files: initial=%v incremental=%v (%.2f us/file) xattrCalls=%d", init20k, inc20k, float64(inc20k.Microseconds())/20000, xattr20k)
	if xattr1k != 0 || xattr20k != 0 {
		t.Fatalf("incremental xattr calls: 1k=%d 20k=%d, want 0 and 0", xattr1k, xattr20k)
	}
	perFile1k := float64(inc1k.Nanoseconds()) / 1000
	perFile20k := float64(inc20k.Nanoseconds()) / 20000
	if perFile20k > perFile1k*3.0+float64(50*time.Microsecond) {
		t.Fatalf("incremental stat per-file cost scaled superlinearly: 1k=%.1fns/file 20k=%.1fns/file", perFile1k, perFile20k)
	}
}

// TestFolderLinkCaptureVolumeGrowth indexes a 256 MiB folder containing
// unique non-repeating files, symlinks, and extended attributes, verifying
// local Volume growth stays under 1% of the linked bytes and reads and restores
// round-trip cleanly. The Volume stores only references to the linked chunks,
// so its share of a larger folder is no higher.
func TestFolderLinkCaptureVolumeGrowth(t *testing.T) {
	// Build a folder with 4 unique 64 MiB files, a symlink, and xattrs.
	ctx := t.Context()
	h := newLinkedWorld(t, objKey)
	folder := t.TempDir()
	const (
		numBigFiles = 4
		bigFileSize = int64(64 << 20)
	)
	for i := range numBigFiles {
		p := filepath.Join(folder, fmt.Sprintf("part-%02d.bin", i))
		writePatternFile(t, p, uint64(i+1), bigFileSize)
	}
	metaFile := filepath.Join(folder, "readme.txt")
	if err := os.WriteFile(metaFile, []byte("backup manifest"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(metaFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lsetxattr(metaFile, "user.finder.tags", []byte("Orange\n7"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("./part-00.bin", filepath.Join(folder, "latest.bin")); err != nil {
		t.Fatal(err)
	}

	// Capture the folder in place and measure primary Volume growth.
	dest := []string{"big-files"}
	opts := unixfs_folder.FolderLinkOptions{
		IncludeSymlinks:    true,
		IncludeXattrs:      true,
		HonorBackupExclude: true,
		Background:         true,
	}
	link, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, folder, dest, opts)
	if err != nil {
		t.Fatal(err)
	}
	volBefore := h.vol.bytes.Load()
	start := time.Now()
	var linkedFiles, linkedBytes uint64
	if err := link.Sync(ctx, func(files, b uint64) error {
		linkedFiles, linkedBytes = files, b
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Require every byte linked and the primary Volume nearly unchanged.
	elapsed := time.Since(start)
	volGrowth := h.vol.bytes.Load() - volBefore
	t.Logf("captured %d entries (%d bytes) in %v; primary Volume growth = %d bytes (%.4f%%)",
		linkedFiles, linkedBytes, elapsed, volGrowth, float64(volGrowth)*100/float64(linkedBytes))
	if linkedBytes < uint64(numBigFiles*bigFileSize) {
		t.Fatalf("linkedBytes = %d, want >= %d", linkedBytes, numBigFiles*bigFileSize)
	}
	if limit := numBigFiles * bigFileSize / 100; volGrowth >= limit {
		t.Fatalf("primary Volume grew by %d bytes, want < %d (1%% of the big files)", volGrowth, limit)
	}

	// Spot-read from the start, middle, and end of each big file through FileSegmentStore.
	drive := h.openDriveHandle(t, objKey, dest)
	wantBuf := make([]byte, 64<<10)
	gotBuf := make([]byte, 64<<10)
	for i := range numBigFiles {
		name := fmt.Sprintf("part-%02d.bin", i)
		fh, err := drive.Lookup(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, off := range []int64{0, bigFileSize / 2, bigFileSize - int64(len(wantBuf))} {
			fillUniquePattern(wantBuf, uint64(i+1), uint64(off))
			n, err := fh.ReadAt(ctx, off, gotBuf)
			if err != nil && !errors.Is(err, io.EOF) {
				fh.Release()
				t.Fatalf("%s ReadAt(%d): %v", name, off, err)
			}
			if n != int64(len(wantBuf)) || !bytes.Equal(gotBuf, wantBuf) {
				fh.Release()
				t.Fatalf("%s ReadAt(%d) content mismatch (n=%d)", name, off, n)
			}
		}
		fh.Release()
	}

	// Restore readme.txt and latest.bin (filtering out the big files from copy)
	// and verify permissions, symlink target, and xattr round-trip intact.
	restored := filepath.Join(t.TempDir(), "restored")
	filter := func(_ context.Context, rel string, _ unixfs.FSCursorNodeType) (bool, error) {
		return !strings.HasPrefix(rel, "part-"), nil
	}
	if err := unixfs_sync.SyncWithOptions(ctx, restored, drive, unixfs_sync.DeleteMode_DeleteMode_NONE, filter, unixfs_sync.SyncOptions{
		PreserveXattrs:     true,
		PreserveLinkTarget: true,
	}); err != nil {
		t.Fatal(err)
	}
	gotTarget, err := os.Readlink(filepath.Join(restored, "latest.bin"))
	if err != nil || gotTarget != "./part-00.bin" {
		t.Fatalf("restored latest.bin target = %q (err=%v), want ./part-00.bin", gotTarget, err)
	}
	fi, err := os.Lstat(filepath.Join(restored, "readme.txt"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("restored readme.txt perm = %04o (err=%v), want 0600", fi.Mode().Perm(), err)
	}

	// The host may add an ACL to every new file, so check only the test's xattr.
	xas, _, err := unixfs_block.ReadDiskXattrs(filepath.Join(restored, "readme.txt"))
	restoredTags := &unixfs_block.FSNode{Xattrs: xas}
	if err != nil || string(restoredTags.GetXattrValue("user.finder.tags")) != "Orange\n7" {
		t.Fatalf("restored readme.txt xattrs = %v (err=%v), want user.finder.tags=Orange\\n7", xas, err)
	}
}

// TestFolderLinkSymlinkedAncestorForbiddenSpacewave verifies that linking a
// symlinked ancestor of ~/.spacewave (both when ~/.spacewave already exists
// and when it is created after NewFolderLinkWithOptions) still skips
// ~/.spacewave unconditionally, and that relative SPACEWAVE_STATE_PATH is
// also refused.
func TestFolderLinkSymlinkedAncestorForbiddenSpacewave(t *testing.T) {
	// Point HOME at a real directory where ~/.spacewave does NOT exist yet,
	// and create a symlinked ancestor pointing to HOME.
	ctx := t.Context()
	realHome := t.TempDir()
	t.Setenv("HOME", realHome)
	t.Setenv("SPACEWAVE_STATE_PATH", "")
	if err := os.WriteFile(filepath.Join(realHome, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	aliasParent := t.TempDir()
	homeAlias := filepath.Join(aliasParent, "home-alias")
	if err := os.Symlink(realHome, homeAlias); err != nil {
		t.Fatal(err)
	}

	// Construct FolderLink through the symlinked ancestor before ~/.spacewave exists.
	h := newLinkedWorld(t, objKey)
	dest := []string{"aliased"}
	opts := unixfs_folder.FolderLinkOptions{IncludeSymlinks: true, IncludeXattrs: true, HonorBackupExclude: true}
	link, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, homeAlias, dest, opts)
	if err != nil {
		t.Fatal(err)
	}

	// Create ~/.spacewave AFTER NewFolderLinkWithOptions and run Sync.
	stateDir := filepath.Join(realHome, ".spacewave")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "p_local_main.s4wave"), []byte("volume"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := link.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}

	// Verify keep.txt was captured while .spacewave was skipped through the alias.
	driveRoot := h.openDriveHandle(t, objKey, dest)
	if _, err := driveRoot.Lookup(ctx, "keep.txt"); err != nil {
		t.Fatalf("keep.txt missing from aliased capture: %v", err)
	}
	if _, err := driveRoot.Lookup(ctx, ".spacewave"); err == nil {
		t.Fatal(".spacewave leaked through symlinked ancestor")
	}

	// Verify linking directly to the aliased .spacewave path is refused.
	if _, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, filepath.Join(homeAlias, ".spacewave"), []string{"bad"}, opts); !errors.Is(err, unixfs_folder.ErrForbiddenFolder) {
		t.Fatalf("aliased .spacewave root error = %v, want ErrForbiddenFolder", err)
	}

	// Verify relative SPACEWAVE_STATE_PATH is resolved with filepath.Abs and refused.
	relBase := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(relBase); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	t.Setenv("SPACEWAVE_STATE_PATH", "rel-state")
	relStateAbs := filepath.Join(relBase, "rel-state")
	if err := os.MkdirAll(relStateAbs, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, relStateAbs, []string{"bad-rel"}, opts); !errors.Is(err, unixfs_folder.ErrForbiddenFolder) {
		t.Fatalf("relative SPACEWAVE_STATE_PATH root error = %v, want ErrForbiddenFolder", err)
	}
}

// TestFolderLinkRedeclaredDirectoryPreservesXattrs verifies that when a
// directory is removed from the Drive while SegmentIndex still caches its
// matching EntryStat, the next Sync re-declares the directory and restores
// its extended attributes.
func TestFolderLinkRedeclaredDirectoryPreservesXattrs(t *testing.T) {
	// Capture a folder containing a subdirectory with a real user.* xattr.
	ctx := t.Context()
	h := newLinkedWorld(t, objKey)
	folder := t.TempDir()
	taggedDir := filepath.Join(folder, "Tagged")
	if err := os.MkdirAll(taggedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taggedDir, "item.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lsetxattr(taggedDir, "user.dir.label", []byte("important"), 0); err != nil {
		t.Fatal(err)
	}
	dest := []string{"redeclare"}
	opts := unixfs_folder.FolderLinkOptions{IncludeSymlinks: true, IncludeXattrs: true, HonorBackupExclude: true}
	link, err := unixfs_folder.NewFolderLinkWithOptions(h.eng, h.idx, objKey, folder, dest, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := link.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}

	// Remove the directory directly from the Drive while leaving SegmentIndex EntryStat intact.
	rtx, err := h.eng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	fsType, _, err := unixfs_world.LookupFsType(ctx, rtx, objKey)
	rtx.Discard()
	if err != nil {
		t.Fatal(err)
	}
	writer := unixfs_world.NewBatchFSWriter(world.NewEngineWorldState(h.eng, true), objKey, fsType, "")
	if err := writer.Remove(dest, "Tagged"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	writer.Release()

	// Re-sync with the cached EntryStat still present and confirm the re-declared
	// directory retains its extended attribute.
	if err := link.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	driveRoot := h.openDriveHandle(t, objKey, dest)
	dirHandle, err := driveRoot.Lookup(ctx, "Tagged")
	if err != nil {
		t.Fatal(err)
	}
	defer dirHandle.Release()
	xas, err := dirHandle.GetXattrs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(xas, func(xa unixfs.FSXattr) bool {
		return xa.Name == "user.dir.label" && string(xa.Value) == "important"
	}) {
		t.Fatalf("re-declared Tagged dir xattrs = %v, want user.dir.label=important", xas)
	}
}
