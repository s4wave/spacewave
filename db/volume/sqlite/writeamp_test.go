//go:build !js && !wasip1

package volume_sqlite_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/coord"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	sqlite_common "github.com/s4wave/spacewave/db/store/kvtx/sqlite/common"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/volume"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	volume_sqlite "github.com/s4wave/spacewave/db/volume/sqlite"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// writeAmpEnv names the environment variable that runs
// TestWriteAmplification, which seeds and drives a World for minutes.
const writeAmpEnv = "SPACEWAVE_SQLITE_WRITE_AMP"

// TestWriteAmplification drives a World on a SQLite Volume with writer turns
// shaped like Hyperline's: status writes to existing desktop objects, course
// results that create an object with three quads, and lobby chat writes. It
// reports, per turn, the WAL bytes SQLite appended, read exactly from the
// WAL-index header, and the value bytes each key family committed, so a
// change to the store's statements can be compared on the same workload.
//
// It also reports the bytes the whole process wrote, physical and logical, so
// the same turns can run on the s4db Volume for comparison.
//
// It runs only with SPACEWAVE_SQLITE_WRITE_AMP=1. The suffixes _TURNS and
// _SEED size the run, _VOLUME=s4db selects the s4db Volume, _PAGE sets the
// SQLite page size of the fresh file and _DIR keeps the files there.
func TestWriteAmplification(t *testing.T) {
	// Skip unless asked, and size the run.
	if os.Getenv(writeAmpEnv) != "1" {
		t.Skip("set " + writeAmpEnv + "=1 to measure the SQLite Volume's write amplification")
	}
	turns := envInt(writeAmpEnv+"_TURNS", 1500)
	seed := envInt(writeAmpEnv+"_SEED", 20000)
	ctx := context.Background()
	dir := t.TempDir()
	if d := os.Getenv(writeAmpEnv + "_DIR"); d != "" {
		dir = d
	}
	kind := os.Getenv(writeAmpEnv + "_VOLUME")

	// Name the file.
	path := filepath.Join(dir, "world.db")
	if kind == "s4db" {
		path = filepath.Join(dir, "world.s4wave")
	}

	// Open the World on the Volume and seed it.
	w := openAmpWorld(ctx, t, kind, path, ampOptions{page: int32(envInt(writeAmpEnv+"_PAGE", 0))})
	closed := false
	defer func() {
		if !closed {
			w.close()
		}
	}()
	desktops, lobbies := seed/4, 100
	for start := 0; start < seed; start += 500 {
		end := min(start+500, seed)
		if err := w.commit(ctx, func(ctx context.Context, ws *world_block.WorldState) error {
			for i := start; i < end; i++ {
				if err := seedObject(ctx, ws, i, desktops, lobbies); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Drive the turns, sampling the log before and after each.
	before := w.sample(t)
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed workload.
	var frames, restarts int64
	last := before.log
	start := time.Now()
	lat := make([]time.Duration, 0, turns)
	for i := range turns {
		t0 := time.Now()
		if err := w.commit(ctx, func(ctx context.Context, ws *world_block.WorldState) error {
			return ampTurn(ctx, ws, rng, seed+i, desktops, lobbies)
		}); err != nil {
			t.Fatal(err)
		}
		lat = append(lat, time.Since(t0))
		if !w.sqlite {
			continue
		}
		now := readWALIndex(t, path)
		if now.salt != last.salt || now.mxFrame < last.mxFrame {
			restarts++
			frames += int64(now.mxFrame)
		} else {
			frames += int64(now.mxFrame - last.mxFrame)
		}
		last = now
	}
	took := time.Since(start)
	after := w.sample(t)
	if w.sqlite && os.Getenv(writeAmpEnv+"_DIR") != "" {
		snapshotAmp(t, path)
	}

	// Report each quantity per turn.
	n := float64(turns)
	frameBytes := float64(last.pageSize + 24)
	t.Logf("volume=%s turns=%d seed=%d took=%v (%.2f ms/turn) page=%d", w.kind, turns, seed, took, float64(took.Microseconds())/n/1000, last.pageSize)

	// Report the turns' commit latency quantiles and what the process, the
	// log, the file and the writer queue spent on them.
	slices.Sort(lat)
	t.Logf("turn latency: p50 %v p99 %v max %v", lat[len(lat)/2], lat[len(lat)*99/100], lat[len(lat)-1])
	t.Logf("process writes: %.1f KiB/turn physical, %.1f KiB/turn logical", float64(after.io.physical-before.io.physical)/n/1024, float64(after.io.logical-before.io.logical)/n/1024)
	t.Logf("wal: %.1f frames/turn, %.1f KiB/turn, %d restarts", float64(frames)/n, float64(frames)*frameBytes/n/1024, restarts)
	t.Logf("file growth: %.1f KiB/turn", float64(after.fileBytes-before.fileBytes)/n/1024)
	t.Logf("writer hold: %.2f ms/turn fg, %.2f ms/turn bg", float64((after.stats.ForegroundHold-before.stats.ForegroundHold).Microseconds())/n/1000,
		float64((after.stats.BackgroundHold-before.stats.BackgroundHold).Microseconds())/n/1000)
	for i, v := range after.flows.Values {
		var b volume.ValueFlow
		if i < len(before.flows.Values) {
			b = before.flows.Values[i]
		}
		t.Logf("family %-8s written %.1f KiB/turn freed %.1f KiB/turn", v.Family, float64(v.Written-b.Written)/n/1024, float64(v.Freed-b.Freed)/n/1024)
	}
	for i, p := range after.flows.Puts {
		b := before.flows.Puts[i]
		if p.Blocks != b.Blocks || p.Existing != b.Existing {
			t.Logf("put %-7s %.2f blocks/turn %.2f KiB/turn existing %.2f/turn", p.Path, float64(p.Blocks-b.Blocks)/n, float64(p.Bytes-b.Bytes)/n/1024, float64(p.Existing-b.Existing)/n)
		}
	}

	// Close the World and count what closing wrote: s4db's memtable flush
	// and SQLite's last checkpoint belong to the turns.
	w.close()
	closed = true
	io := readIOBytes(t)
	t.Logf("process writes with close: %.1f KiB/turn physical, %.1f KiB/turn logical", float64(io.physical-before.io.physical)/n/1024, float64(io.logical-before.io.logical)/n/1024)
}

// snapshotAmp copies the database, its log and its WAL-index to a snap
// directory beside path before close checkpoints and truncates the log, so a
// reader can map each logged frame to the b-tree that owns its page.
func snapshotAmp(t *testing.T, path string) {
	dst := filepath.Join(filepath.Dir(path), "snap")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, suf := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(path + suf)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.Base(path)+suf), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// ampWorld is a World engine on a SQLite Volume in a testbed.
type ampWorld struct {
	tb     *testbed.Testbed
	kind   string
	sqlite bool
	path   string
	engine *world_block.Engine
	rels   []func()
}

// openAmpWorld opens the World in the file at path as Hyperline opens its
// World's file: s4db with defaults, or SQLite with a 64 GiB mmap and no cache
// size. The testbed starts the Volume from its Config alone, so SQLite keeps
// the store's 64 MiB WAL bound where Hyperline sets 512 MiB. opts adds the
// store and controller settings a test needs.
func openAmpWorld(ctx context.Context, t *testing.T, kind, path string, opts ampOptions) *ampWorld {
	// Pick the Volume.
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	var conf testbed.Option
	switch kind {
	case "s4db":
		conf = testbed.WithVolumeConfig(&volume_s4db.Config{Path: path, StoreConfig: opts.store, VolumeConfig: opts.controller})
	case "", "sqlite":
		kind = "sqlite"
		conf = testbed.WithVolumeConfig(&volume_sqlite.Config{
			Path: path, Table: "world", MmapSize: 64 << 30, PageSize: opts.page,
			StoreConfig: opts.store, VolumeConfig: opts.controller,
		})
	default:
		t.Fatalf("unknown volume %q", kind)
	}

	// Open it in a testbed.
	tb, err := testbed.NewTestbed(ctx, le, conf)
	if err != nil {
		t.Fatal(err)
	}
	w := &ampWorld{tb: tb, kind: kind, sqlite: kind == "sqlite", path: path}

	// Build the empty root cursor the authority starts from.
	base, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		w.close()
		t.Fatal(err)
	}
	w.rels = append(w.rels, base.Release)

	// Open the engine at the authority's head.
	name := "world:write-amp"
	scope := coord.Scope{VolumeID: tb.Volume.GetID(), ObjectStoreID: name, ParticipantID: "amp"}
	authority := world_block.NewLocalAuthority(le, base, name, tb.Volume, scope)
	head, err := authority.Head(ctx)
	if err != nil {
		w.close()
		t.Fatal(err)
	}
	root := base.Clone()
	root.SetRootRef(head.Root)
	w.rels = append(w.rels, root.Release)
	if w.engine, err = world_block.NewEngine(ctx, le, root, world_mock.LookupMockOp, authority, false); err != nil {
		w.close()
		t.Fatal(err)
	}
	return w
}

// ampOptions is how a test opens its World's Volume beyond the file.
type ampOptions struct {
	// page sets a fresh SQLite file's page size. Zero keeps the default.
	page int32
	// store configures the Volume's store. Nil keeps the defaults.
	store *store_kvtx.Config
	// controller configures the Volume's controller. Nil keeps the defaults.
	controller *volume_controller.Config
}

// close releases the engine, the cursors and the testbed.
func (w *ampWorld) close() {
	if w.engine != nil {
		_ = w.engine.Close()
	}
	for _, v := range slices.Backward(w.rels) {
		v()
	}
	w.tb.Release()
}

// commit runs fn in one World operation in one write transaction.
func (w *ampWorld) commit(ctx context.Context, fn func(ctx context.Context, ws *world_block.WorldState) error) error {
	// Open the transaction and apply fn as one operation.
	tx, err := w.engine.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()
	if _, _, err := tx.ApplyWorldOp(ctx, &ampOp{fn: fn}, ""); err != nil {
		return err
	}

	// Commit it.
	return tx.Commit(ctx)
}

// ampSample is what the Volume and its file had written at one moment.
type ampSample struct {
	io        ioBytes
	log       walIndex
	fileBytes int64
	flows     *volume.VolumeFlows
	stats     sqlite_common.StoreStats
}

// sample reads the Volume's flows, the store's writer counters, the file's
// length and the log's WAL-index header.
func (w *ampWorld) sample(t *testing.T) ampSample {
	// Read the process's writes, the Volume's flows and the store's counters.
	s := ampSample{io: readIOBytes(t)}
	if w.sqlite {
		s.log = readWALIndex(t, w.path)
	}
	s.flows = w.tb.Volume.(volume.FlowReporter).GetFlows()
	sqlite_common.EachStoreStats(func(st sqlite_common.StoreStats) {
		if st.File == w.path || strings.HasSuffix(st.File, "/"+filepath.Base(w.path)) {
			s.stats = st
		}
	})

	// Measure the database file.
	fi, err := os.Stat(w.path)
	if err != nil {
		t.Fatal(err)
	}
	s.fileBytes = fi.Size()
	return s
}

// ioBytes counts the bytes the process has written.
type ioBytes struct {
	// physical counts bytes written to the disk.
	physical int64
	// logical counts bytes passed to write calls.
	logical int64
}

// rusageScript prints the diskio_byteswritten and logical_writes fields of
// macOS's rusage_info_v4 for a pid, at offsets 152 and 232.
const rusageScript = `import ctypes, struct, sys
b = ctypes.create_string_buffer(512)
if ctypes.CDLL("/usr/lib/libproc.dylib").proc_pid_rusage(int(sys.argv[1]), 4, b): sys.exit("proc_pid_rusage failed")
print(struct.unpack_from("<Q", b, 152)[0], struct.unpack_from("<Q", b, 232)[0])`

// readIOBytes reads the process's write counters: write_bytes and wchar from
// /proc/self/io on Linux, proc_pid_rusage through python3 on macOS.
func readIOBytes(t *testing.T) ioBytes {
	// Read Linux's counters.
	var io ioBytes
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile("/proc/self/io")
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(b)) {
			name, val, _ := strings.Cut(strings.TrimSpace(line), ": ")
			n, _ := strconv.ParseInt(val, 10, 64)
			switch name {
			case "write_bytes":
				io.physical = n
			case "wchar":
				io.logical = n
			}
		}
		return io
	}

	// Ask libproc on macOS.
	out, err := exec.Command("python3", "-I", "-c", rusageScript, strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Sscan(string(out), &io.physical, &io.logical); err != nil {
		t.Fatal(err)
	}
	return io
}

// walIndex is the part of SQLite's WAL-index header the test reads.
type walIndex struct {
	pageSize uint32
	mxFrame  uint32
	salt     uint64
}

// readWALIndex reads the first WAL-index header in the -shm file beside path:
// the page size at offset 14, the last valid frame at 16 and the salts at 32,
// in native byte order, which is little-endian on every host the test runs on.
func readWALIndex(t *testing.T, path string) walIndex {
	// Read the header.
	f, err := os.Open(path + "-shm")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var hdr [48]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		t.Fatal(err)
	}

	// Decode its fields. A page size field of 1 means 65536.
	ps := uint32(binary.LittleEndian.Uint16(hdr[14:]))
	if ps == 1 {
		ps = 65536
	}
	return walIndex{pageSize: ps, mxFrame: binary.LittleEndian.Uint32(hdr[16:]), salt: binary.LittleEndian.Uint64(hdr[32:])}
}

// seedObject writes seed object i: a desktop, a lobby or a course result.
func seedObject(ctx context.Context, ws *world_block.WorldState, i, desktops, lobbies int) error {
	switch {
	case i < desktops:
		_, err := putAmpObject(ctx, ws, fmt.Sprintf("desktop/%06d", i), ampBody("desktop", i, 0, 600))
		return err
	case i < desktops+lobbies:
		_, err := putAmpObject(ctx, ws, fmt.Sprintf("lobby/%04d", i-desktops), ampBody("lobby", i, 0, 900))
		return err
	default:
		return putResult(ctx, ws, i, desktops)
	}
}

// ampTurn runs one writer turn: a status write in 6 of 10, a course result
// in 3 and a chat write to a lobby in 1.
func ampTurn(ctx context.Context, ws *world_block.WorldState, rng *rand.Rand, i, desktops, lobbies int) error {
	switch r := rng.IntN(10); {
	case r < 6:
		d := rng.IntN(desktops)
		_, err := putAmpObject(ctx, ws, fmt.Sprintf("desktop/%06d", d), ampBody("desktop", d, i, 600))
		return err
	case r < 9:
		return putResult(ctx, ws, i, desktops)
	default:
		l := rng.IntN(lobbies)
		_, err := putAmpObject(ctx, ws, fmt.Sprintf("lobby/%04d", l), ampBody("lobby", l, i, 900))
		return err
	}
}

// putResult creates course result i with its quads to its type, its player's
// desktop and its lobby.
func putResult(ctx context.Context, ws *world_block.WorldState, i, desktops int) error {
	// Create the result object.
	key := fmt.Sprintf("result/%08d", i)
	if _, err := putAmpObject(ctx, ws, key, ampBody("result", i, 0, 512)); err != nil {
		return err
	}

	// Link it.
	return ws.InsertGraphQuads(ctx, []world.GraphQuad{
		world.NewGraphQuadWithKeys(key, "<type>", "type/result", ""),
		world.NewGraphQuadWithKeys(key, "<player>", fmt.Sprintf("desktop/%06d", i*7919%desktops), ""),
		world.NewGraphQuadWithKeys(key, "<lobby>", fmt.Sprintf("lobby/%04d", i%100), ""),
	})
}

// ampBody is an object body of n bytes that differs per object and version.
func ampBody(kind string, i, version, n int) string {
	head := kind + " " + strconv.Itoa(i) + " v" + strconv.Itoa(version) + " "
	return head + strings.Repeat("x", max(n-len(head), 0))
}

// putAmpObject writes body as a block and creates or points key at it. It
// reports whether it created the object.
func putAmpObject(ctx context.Context, ws world.WorldState, key, body string) (bool, error) {
	// Write the body through the World's storage.
	c, err := ws.BuildStorageCursor(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	btx, bcs := c.BuildTransaction(nil)
	bcs.SetBlock(block_mock.NewExample(body), true)
	ref, _, err := btx.Write(ctx, true)
	if err != nil {
		return false, err
	}

	// Point the World's ref at the written block.
	next := c.GetRef().Clone()
	next.RootRef = ref

	// Point an existing object at it, or create the object.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil || found {
		if err == nil {
			_, err = obj.SetRootRef(ctx, next, nil)
		}
		world.ReleaseObjectState(obj)
		return false, err
	}
	created, err := ws.CreateObject(ctx, key, next)
	world.ReleaseObjectState(created)
	return err == nil, err
}

// envInt reads a positive integer from the environment, or def.
func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return def
}

// ampOp runs fn on the block World as one in-process operation. It is never
// encoded.
type ampOp struct {
	fn func(ctx context.Context, ws *world_block.WorldState) error
}

// TypeID identifies the operation.
func (*ampOp) TypeID() string { return "volume-sqlite-write-amp" }

// MarshalVT refuses: the operation is never encoded.
func (*ampOp) MarshalVT() ([]byte, error) { return nil, errAmpOp }

// UnmarshalVT refuses: the operation is never encoded.
func (*ampOp) UnmarshalVT([]byte) error { return errAmpOp }

// ApplyWorldOp hands the block World to fn.
func (o *ampOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	bws, ok := ws.(*world_block.WorldState)
	if !ok {
		return false, errors.Errorf("write amp op needs a block World, got %T", ws)
	}
	return false, o.fn(ctx, bws)
}

// errAmpOp is returned by ampOp's codec.
var errAmpOp = errors.New("write amp op is not encoded")
