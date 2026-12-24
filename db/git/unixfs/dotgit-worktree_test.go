package unixfs_git

import (
	"bytes"
	"context"
	"crypto"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/format/index"
	"github.com/go-git/go-git/v6/plumbing/hash"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// TestDotGitWorktreeProjection checks the files a worktree adds to or replaces
// in the projection of its repository.
func TestDotGitWorktreeProjection(t *testing.T) {
	// Store a bare repository whose HEAD names another branch.
	ctx := t.Context()
	storer := memory.NewStorage()
	cfg := config.NewConfig()
	cfg.Core.IsBare = true
	if err := storer.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, "refs/heads/main")); err != nil {
		t.Fatal(err)
	}

	// Project it with a worktree on an unborn branch.
	worktree, err := NewDotGitWorktree("repo/a \"b\"/worktree", plumbing.NewSymbolicReference(plumbing.HEAD, "refs/heads/topic"), &index.Index{
		Version: 4,
		Entries: []*index.Entry{
			{Name: "z.go", Hash: plumbing.NewHash("1111111111111111111111111111111111111111"), Mode: filemode.Regular, ModifiedAt: time.Unix(1700000000, 5), Size: 4},
			{Name: "a.go", Hash: plumbing.NewHash("2222222222222222222222222222222222222222"), Mode: filemode.Executable, CreatedAt: time.Unix(-5, 0)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	handle, err := unixfs.NewFSHandle(newTestDotGitCursor(t, storer, WithDotGitWritable(true), WithDotGitWorktree(worktree)))
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()

	// The layout gains an index, and loses the empty shallow file that would
	// make Git treat the checkout as a shallow clone.
	names := readHandleNames(t, ctx, handle)
	want := []string{"HEAD", "config", "description", "hooks", "index", "info", "logs", "modules", "objects", "packed-refs", "refs"}
	if !slices.Equal(names, want) {
		t.Fatalf("entries = %v, want %v", names, want)
	}

	// HEAD comes from the worktree and the config describes a checkout.
	if got := string(readDotGitFile(t, ctx, handle, "HEAD")); got != "ref: refs/heads/topic\n" {
		t.Fatalf("HEAD = %q", got)
	}
	parsed, err := config.ReadConfig(bytes.NewReader(readDotGitFile(t, ctx, handle, "config")))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Core.IsBare {
		t.Fatal("projected worktree config is bare")
	}
	if got := parsed.Raw.Section(DotGitConfigSection).Option(DotGitConfigWorktreeKey); got != "repo/a \"b\"/worktree" {
		t.Fatalf("config worktree = %q", got)
	}

	// The index decodes with its entries in order and its checksum intact.
	var idx index.Index
	content := readDotGitFile(t, ctx, handle, "index")
	if err := index.NewDecoder(bytes.NewReader(content), hash.New(crypto.SHA1)).Decode(&idx); err != nil {
		t.Fatal(err)
	}
	if idx.Version != 2 || len(idx.Entries) != 2 || idx.Entries[0].Name != "a.go" || idx.Entries[1].Name != "z.go" {
		t.Fatalf("unexpected index version %d entries %v", idx.Version, idx.Entries)
	}
	if ent := idx.Entries[1]; !ent.ModifiedAt.IsZero() || ent.Size != 0 {
		t.Fatalf("index carries the stat data of another file: %v", ent)
	}

	// The projection rejects writes even when they were requested.
	indexHandle, _, err := handle.LookupPath(ctx, "index")
	if err != nil {
		t.Fatal(err)
	}
	defer indexHandle.Release()
	if err := indexHandle.WriteAt(ctx, 0, []byte("x"), time.Now()); err != unixfs_errors.ErrReadOnly {
		t.Fatalf("index write = %v, want ErrReadOnly", err)
	}
}

// TestDotGitIndexWithoutWorktree reads an index node of a projection that has no
// worktree.
func TestDotGitIndexWithoutWorktree(t *testing.T) {
	// Nothing lists such a node, so build it here.
	cursor := newTestDotGitCursor(t, memory.NewStorage())
	defer cursor.Release()
	ops := newDotGitFSCursorOps(cursor)
	ops.node = newDotGitFileNode("index", []string{"index"}, nil)
	if content, err := ops.content(t.Context()); !errors.Is(err, unixfs_errors.ErrNotExist) {
		t.Fatalf("index = %q, %v, want %v", content, err, unixfs_errors.ErrNotExist)
	}
}

// TestDotGitWorktreeIndexVersions checks the index versions Git must accept.
func TestDotGitWorktreeIndexVersions(t *testing.T) {
	tests := []struct {
		name    string
		idx     *index.Index
		version uint32
		entries int
	}{
		{name: "nil", version: 2},
		{name: "empty", idx: &index.Index{}, version: 2},
		{name: "extended flags", idx: &index.Index{Version: 2, Entries: []*index.Entry{{Name: "new", IntentToAdd: true}}}, version: 3, entries: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Encode the index.
			content, err := encodeDotGitIndex(tt.idx)
			if err != nil {
				t.Fatal(err)
			}

			// Decode it, which verifies the checksum.
			var idx index.Index
			if err := index.NewDecoder(bytes.NewReader(content), hash.New(crypto.SHA1)).Decode(&idx); err != nil {
				t.Fatal(err)
			}
			if idx.Version != tt.version || len(idx.Entries) != tt.entries {
				t.Fatalf("version %d with %d entries, want version %d with %d", idx.Version, len(idx.Entries), tt.version, tt.entries)
			}
		})
	}
}

// TestDotGitPackedRefsSortedByName checks the order Git's bisection relies on.
func TestDotGitPackedRefsSortedByName(t *testing.T) {
	// Store references whose hash order is the reverse of their name order.
	storer := memory.NewStorage()
	for name, hash := range map[plumbing.ReferenceName]string{
		"refs/heads/a": "3333333333333333333333333333333333333333",
		"refs/heads/b": "2222222222222222222222222222222222222222",
		"refs/tags/v1": "1111111111111111111111111111111111111111",
	} {
		if err := storer.SetReference(plumbing.NewHashReference(name, plumbing.NewHash(hash))); err != nil {
			t.Fatal(err)
		}
	}

	// The file lists them by name.
	content, err := dotGitPackedRefsContent(storer)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for line := range strings.Lines(string(content)) {
		if hash, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok && hash != "#" {
			names = append(names, name)
		}
	}
	if !slices.Equal(names, []string{"refs/heads/a", "refs/heads/b", "refs/tags/v1"}) {
		t.Fatalf("packed-refs order = %v", names)
	}
}

// TestDotGitConcurrentReads checks that concurrent requests, as a mount serves
// them, never use the repository transaction at the same time.
func TestDotGitConcurrentReads(t *testing.T) {
	// Store one object in a repository that detects concurrent use.
	storer := &exclusiveStorer{Storage: memory.NewStorage()}
	obj := &plumbing.MemoryObject{}
	obj.SetType(plumbing.BlobObject)
	if _, err := obj.Write([]byte("content")); err != nil {
		t.Fatal(err)
	}
	objHash, err := storer.SetEncodedObject(obj)
	if err != nil {
		t.Fatal(err)
	}

	// Open the projection.
	handle, err := unixfs.NewFSHandle(newTestDotGitCursor(t, storer))
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()

	// Read the object from many goroutines.
	_, content := makeLooseObjectContent(t, plumbing.BlobObject, []byte("content"))
	path := "objects/" + objHash.String()[:2] + "/" + objHash.String()[2:]
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			// Look up the object.
			child, _, err := handle.LookupPath(t.Context(), path)
			if err != nil {
				t.Error(err)
				return
			}
			defer child.Release()

			// Read all of it.
			buf := make([]byte, len(content))
			if _, err := child.ReadAt(t.Context(), 0, buf); err != nil {
				t.Error(err)
			} else if !bytes.Equal(buf, content) {
				t.Error("unexpected object content")
			}
		})
	}
	wg.Wait()
	if storer.overlapped {
		t.Fatal("concurrent use of the repository transaction")
	}
}

// exclusiveStorer records overlapping object lookups.
type exclusiveStorer struct {
	*memory.Storage
	mtx        sync.Mutex
	overlapped bool
}

// EncodedObject reads an object, holding the storer long enough to overlap.
func (s *exclusiveStorer) EncodedObject(ot plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	if !s.mtx.TryLock() {
		s.overlapped = true
		s.mtx.Lock()
	}
	defer s.mtx.Unlock()
	time.Sleep(time.Millisecond)
	return s.Storage.EncodedObject(ot, h)
}

// readDotGitFile reads a file beneath the projection root.
func readDotGitFile(t *testing.T, ctx context.Context, handle *unixfs.FSHandle, path string) []byte {
	t.Helper()
	child, _, err := handle.LookupPath(ctx, path)
	if err != nil {
		t.Fatalf("lookup %s: %v", path, err)
	}
	defer child.Release()
	return readHandleContent(t, ctx, child)
}
