//go:build darwin || linux

package restart_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	core_backup "github.com/s4wave/spacewave/core/backup"
	backup_restore "github.com/s4wave/spacewave/core/backup/restore"
	"github.com/s4wave/spacewave/core/bstore"
	bstore_world "github.com/s4wave/spacewave/core/bstore/world"
	git_lfs "github.com/s4wave/spacewave/core/git/lfs"
	git_remote "github.com/s4wave/spacewave/core/git/remote"
	"github.com/s4wave/spacewave/core/provider"
	resource_unixfs "github.com/s4wave/spacewave/core/resource/unixfs"
	"github.com/s4wave/spacewave/db/block"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	"github.com/s4wave/spacewave/db/object"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	db_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
)

const (
	// repoKey is the World object of the pushed Git repository.
	repoKey = "repo"
	// lfsKey is the World object that holds the large files.
	lfsKey = "lfs"
	// objectStoreID is the object store written beside the World.
	objectStoreID = "restart"
	// objectKeys is the number of keys each object store commit replaces.
	objectKeys = 64
	// backupName is the file each backup captures.
	backupName = ".zshrc"
)

// stores opens each store family over one database file.
type stores struct {
	tb *testbed.Testbed
	// lfs stores large files in the World.
	lfs *git_lfs.UnixFSStore
	// objects is a transactional store beside the World.
	objects object.ObjectStore
	// gitDir is the local repository pushes read.
	gitDir string
	// commits lists the commits of that repository, oldest first.
	commits []string
	// root is the root directory of the large files.
	root *unixfs.FSHandle
	// home is the directory backups capture.
	home string
}

// openStores opens the database at path, collecting unused blocks on a short
// interval and grace, so its upkeep runs beside the writes. The database has a
// block cache of its own, which starts empty.
func openStores(t *testing.T, path string, commits []string, gitDir string) *stores {
	return openStoresWithGC(t, path, commits, gitDir, true)
}

// openStoresWithGC opens the database at path, running background GC only when
// runGC is true so read-byte measurements do not count overlapping GC scans.
func openStoresWithGC(t *testing.T, path string, commits []string, gitDir string, runGC bool) *stores {
	// Open the World.
	t.Helper()
	ctx := t.Context()
	volCfg := &volume_s4db.Config{
		Path:       path,
		CacheBytes: 32 << 20,
	}
	if runGC {
		volCfg.VolumeConfig = &volume_controller.Config{GcIntervalDur: "10ms"}
		volCfg.StoreConfig = &store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: "250ms"}
	}
	tb, err := testbed.WithTestbedOptions(ctx, []db_testbed.Option{db_testbed.WithVolumeConfig(volCfg)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	s := &stores{tb: tb, gitDir: gitDir, commits: commits, home: t.TempDir()}

	// Open the object store.
	objects, release, err := tb.Volume.AccessObjectStore(ctx, objectStoreID, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	s.objects = objects

	// Create the large file object once and open its root.
	ops := world.NewLookupOpController("restart-ops", tb.EngineID, world.NewSchema(unixfs_world.UnixfsTypes).LookupOp)
	if _, err := tb.Bus.AddController(ctx, ops, nil); err != nil {
		t.Fatal(err)
	}
	ws, sender, fsType := world.NewEngineWorldState(tb.Engine, true), tb.Volume.GetPeerID(), unixfs_world.FSType_FSType_FS_NODE
	obj, found, err := ws.GetObject(ctx, lfsKey)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		if _, _, err := unixfs_world.FsInit(ctx, ws, sender, lfsKey, fsType, nil, true, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	cursor, err := unixfs_world.FollowUnixfsRef(ctx, tb.Logger, ws, &unixfs_world.UnixfsRef{ObjectKey: lfsKey}, sender, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cursor.Release)
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(handle.Release)
	s.root = handle

	// Serve the root to the large file store.
	root := resource_unixfs.NewFSHandleObjectResource(tb.Logger, handle, cursor, nil, ws, lfsKey, fsType, nil)
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(root.GetMux(), "").Register(mux); err != nil {
		t.Fatal(err)
	}
	conn := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))
	client, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(conn))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Release)
	ref := client.AccessRootResource()
	t.Cleanup(ref.Release)
	rootClient, err := ref.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	s.lfs = git_lfs.NewUnixFSStore(s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(rootClient), client)
	return s
}

// write stores revision rev in every family and waits until it is durable.
func (s *stores) write(ctx context.Context, rev int) error {
	for _, write := range []func(context.Context, int) error{
		s.push, s.putLarge, s.backUp, s.putState, s.putObjects,
	} {
		if err := write(ctx, rev); err != nil {
			return err
		}
	}
	if _, err := s.tb.Engine.Sync(ctx); err != nil {
		return err
	}
	_, err := s.tb.Volume.Sync(ctx)
	return err
}

// push moves the master branch to the commit of rev.
func (s *stores) push(ctx context.Context, rev int) error {
	var out strings.Builder
	h := git_remote.NewHelper(s.tb.Engine, repoKey, s.gitDir)
	err := h.Run(ctx, strings.NewReader("push "+s.commits[rev-1]+":refs/heads/master\n\n"), &out)
	if err == nil && out.String() != "ok refs/heads/master\n\n" {
		err = fmt.Errorf("push = %q", out.String())
	}
	return err
}

// largeObject returns the large file of rev and its oid.
func largeObject(rev int) ([]byte, string) {
	var seed [32]byte
	binary.LittleEndian.PutUint64(seed[:], uint64(rev)) //nolint:gosec
	data := make([]byte, 300<<10)
	_, _ = rand.NewChaCha8(seed).Read(data) // a ChaCha8 never fails a Read
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

// putLarge stores the large file of rev.
func (s *stores) putLarge(ctx context.Context, rev int) error {
	data, oid := largeObject(rev)
	return s.lfs.Put(ctx, oid, int64(len(data)), bytes.NewReader(data))
}

// readLargeRange reads size bytes at offset of a large file.
func (s *stores) readLargeRange(ctx context.Context, oid string, offset, size int64) error {
	file, _, err := s.root.LookupPath(ctx, git_lfs.ObjectPath(oid))
	if err != nil {
		return err
	}
	defer file.Release()
	_, err = file.ReadAt(ctx, offset, make([]byte, size))
	return err
}

// readLarge reads the large file of rev whole.
func (s *stores) readLarge(ctx context.Context, rev int) error {
	want, oid := largeObject(rev)
	var got bytes.Buffer
	if err := s.lfs.Get(ctx, oid, int64(len(want)), &got); err != nil {
		return err
	}
	if !bytes.Equal(got.Bytes(), want) {
		return fmt.Errorf("large file %d has other contents", rev)
	}
	return nil
}

// backUp captures a file that holds rev.
func (s *stores) backUp(ctx context.Context, rev int) error {
	if err := os.WriteFile(filepath.Join(s.home, backupName), []byte(strconv.Itoa(rev)), 0o600); err != nil {
		return err
	}
	_, err := core_backup.NewBackupRunner(s.tb.Engine, block_store_filesegment.NewIndex(s.objects, nil), nil, nil).Run(ctx, core_backup.RunOptions{
		HomeDir:   s.home,
		MachineID: "restart",
	})
	return err
}

// snapshots lists the backups, oldest first.
func (s *stores) snapshots(ctx context.Context) ([]string, error) {
	return s4wave_backup.ListBackupSnapshotKeys(ctx, world.NewEngineWorldState(s.tb.Engine, false))
}

// restore restores the file of one backup and returns the revision it holds.
func (s *stores) restore(ctx context.Context, key, dir string) (int, error) {
	source := backup_restore.NewWorldSource("", key, s.tb.Engine, s.tb.Logger)
	snap, err := source.Snapshot(ctx)
	if err != nil {
		return 0, err
	}
	dst := filepath.Join(dir, "restored")
	if err := source.RestoreUnixFS(ctx, s4wave_backup.SnapshotFilesObjectKey(snap.GetSnapshotId()), backupName, dst); err != nil {
		return 0, err
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(string(data))
}

// putState records block store rev.
func (s *stores) putState(ctx context.Context, rev int) error {
	return world.ExecTransaction(ctx, s.tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, err := bstore_world.NewUpdateBlockStoreStateOp(&bstore_world.BlockStoreState{
			Ref: &bstore.BlockStoreRef{ProviderResourceRef: &provider.ProviderResourceRef{
				Id:                strconv.Itoa(rev),
				ProviderId:        "local",
				ProviderAccountId: "restart",
			}},
		}, true).ApplyWorldOp(ctx, s.tb.Logger, ws, s.tb.Volume.GetPeerID())
		return err
	})
}

// readState reads the ID in the state of block store rev.
func (s *stores) readState(ctx context.Context, rev int) (string, error) {
	key := bstore_world.NewBlockStoreStateKey("local", "restart", strconv.Itoa(rev))
	var id string
	_, _, err := world.AccessWorldObject(ctx, world.NewEngineWorldState(s.tb.Engine, false), key, false, func(bcs *block.Cursor) error {
		state, err := bstore_world.UnmarshalBlockStoreState(ctx, bcs)
		id = state.GetRef().GetProviderResourceRef().GetId()
		return err
	})
	return id, err
}

// putObjects sets every object store key to rev in one commit.
func (s *stores) putObjects(ctx context.Context, rev int) error {
	tx, err := s.objects.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()
	for i := range objectKeys {
		if err := tx.Set(ctx, []byte("key/"+strconv.Itoa(i)), []byte(strconv.Itoa(rev))); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// readObjects returns the revision the object store holds, after checking that
// every key holds the same one.
func (s *stores) readObjects(ctx context.Context) (int, error) {
	// Collect the values of the range.
	tx, err := s.objects.NewTransaction(ctx, false)
	if err != nil {
		return 0, err
	}
	defer tx.Discard()
	values := make(map[string]int)
	if err := tx.ScanPrefix(ctx, []byte("key/"), func(_, value []byte) error {
		values[string(value)]++
		return nil
	}); err != nil {
		return 0, err
	}

	// Require one revision.
	for value, count := range values {
		if count != objectKeys {
			return 0, fmt.Errorf("object store mixes revisions: %v", values)
		}
		return strconv.Atoi(value)
	}
	return 0, nil
}

// newRepo creates a local repository with one branch of count commits, each of
// which rewrites one file, and returns its Git directory and commits.
func newRepo(t *testing.T, count int) (string, []string) {
	// Describe the history to git fast-import.
	t.Helper()
	dir := t.TempDir()
	var in strings.Builder
	for rev := 1; rev <= count; rev++ {
		data, _ := largeObject(rev)
		content := hex.EncodeToString(data[:512])
		fmt.Fprintf(&in, "commit refs/heads/master\ncommitter Test <test@example.com> %d +0000\ndata 0\nM 100644 inline file\ndata %d\n%s\n", rev, len(content), content)
	}

	// Import it.
	runGit(t, dir, "", "init", "-q", "--bare")
	runGit(t, dir, in.String(), "fast-import", "--quiet")
	return dir, strings.Fields(runGit(t, dir, "", "rev-list", "--reverse", "master"))
}

// runGit runs git in dir without the host's configuration and returns its
// output.
func runGit(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out)
}

// fetch fetches commit into a new repository and returns its Git directory.
func (s *stores) fetch(t *testing.T, commit string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "", "init", "-q", "--bare")
	h := git_remote.NewHelper(s.tb.Engine, repoKey, dir)
	return dir, h.Run(t.Context(), strings.NewReader("fetch "+commit+" refs/heads/master\n\n"), io.Discard)
}

// branch returns the revision the pushed branch holds, or zero.
func (s *stores) branch(ctx context.Context) (int, error) {
	var out strings.Builder
	if err := git_remote.NewHelper(s.tb.Engine, repoKey, "").Run(ctx, strings.NewReader("list\n\n"), &out); err != nil {
		return 0, err
	}
	for i, commit := range s.commits {
		if strings.Contains(out.String(), commit+" refs/heads/master\n") {
			return i + 1, nil
		}
	}
	return 0, nil
}
