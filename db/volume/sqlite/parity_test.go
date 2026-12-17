//go:build !js && !wasip1

package volume_sqlite_test

import (
	"bufio"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	block_gc "github.com/s4wave/spacewave/db/block/gc"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/volume"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// parityEnv names the environment variable that runs TestVolumeParity.
const parityEnv = "SPACEWAVE_VOLUME_PARITY"

// parityChildEnv marks a test binary the parent started as its writer child.
const parityChildEnv = parityEnv + "_CHILD"

// parityLobbies is the number of lobby objects, as in the write amplification
// test's seed.
const parityLobbies = 100

// parityGrace is the collector's grace period: long enough that the
// controller's sweep under a running writer only frees what aged a second,
// short enough that the parent collects everything after a short wait.
const parityGrace = time.Second

// TestVolumeParity runs the same World turns on the s4db and SQLite Volumes
// with the collector freeing, and checks each Volume through process kills:
// every acknowledged commit survives, the recovered head is a whole turn the
// run began, the World equals the model of that turn, every named block reads
// back and matches its hash, and all of it still holds after the collector
// frees what the head no longer reaches. It then measures each Volume's bytes
// per turn with collection, maintenance and close counted, and its writer
// latency while the collector runs.
//
// It runs only with SPACEWAVE_VOLUME_PARITY=1. The suffixes _VOLUME picks one
// Volume, _SEED sizes the seeded World, _ROUNDS counts the kills, _TURNS sizes
// the cost run and _WSEED picks the turns.
func TestVolumeParity(t *testing.T) {
	// Run the writer child when the parent started this process as one.
	if os.Getenv(parityChildEnv) == "1" {
		runParityChild(t)
		return
	}
	if os.Getenv(parityEnv) != "1" {
		t.Skip("set " + parityEnv + "=1 to check the s4db and SQLite Volumes through kills and collection")
	}

	// Check and measure each Volume.
	kinds := []string{"s4db", "sqlite"}
	if k := os.Getenv(parityEnv + "_VOLUME"); k != "" {
		kinds = []string{k}
	}
	for _, kind := range kinds {
		t.Run(kind+"/crash", func(t *testing.T) { runParityCrash(t, kind) })
		t.Run(kind+"/cost", func(t *testing.T) { runParityCost(t, kind) })
	}
}

// parityOptions opens a disposable Volume that frees, with a short grace and
// the controller's sweep every 100 ms, so collection runs under the writer.
func parityOptions() ampOptions {
	return ampOptions{
		store:      &store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: parityGrace.String()},
		controller: &volume_controller.Config{GcIntervalDur: "100ms"},
	}
}

// quietParityOptions are parityOptions without the controller's sweep, so
// a recovery's walks see only what its own collection frees.
func quietParityOptions() ampOptions {
	opts := parityOptions()
	opts.controller = &volume_controller.Config{GcIntervalDur: "0s"}
	return opts
}

// parityPath names the Volume file of kind in dir.
func parityPath(dir, kind string) string {
	if kind == "s4db" {
		return filepath.Join(dir, "world.s4wave")
	}
	return filepath.Join(dir, "world.db")
}

// parityModel is the World the seed and the turns build: each object's body.
// A result's quads follow from its index.
type parityModel struct {
	// seed counts the seeded objects, desktops the seeded desktops.
	seed, desktops int
	// wseed picks the turns.
	wseed uint64
	// turn is the last turn applied.
	turn int
	// bodies maps each object's key to its body.
	bodies map[string]string
}

// parityOp is one turn's change to one object.
type parityOp struct {
	// kind is what the turn does.
	kind parityOpKind
	// key and body are the object and its new body.
	key, body string
	// n is a new result's index.
	n int
}

// parityOpKind is what a turn does.
type parityOpKind int

const (
	// parityWrite points an existing desktop or lobby at a new body.
	parityWrite parityOpKind = iota
	// parityResult creates a result with its three quads.
	parityResult
	// parityDelete deletes a result and its quads.
	parityDelete
)

// newParityModel returns the seeded World, as seedObject writes it.
func newParityModel(seed int, wseed uint64) *parityModel {
	m := &parityModel{seed: seed, desktops: seed / 4, wseed: wseed, bodies: make(map[string]string, seed)}
	for i := range seed {
		switch {
		case i < m.desktops:
			m.bodies[fmt.Sprintf("desktop/%06d", i)] = ampBody("desktop", i, 0, 600)
		case i < m.desktops+parityLobbies:
			m.bodies[fmt.Sprintf("lobby/%04d", i-m.desktops)] = ampBody("lobby", i, 0, 900)
		default:
			m.bodies[resultKey(i)] = ampBody("result", i, 0, 512)
		}
	}
	return m
}

// resultKey is the key of result n.
func resultKey(n int) string {
	return fmt.Sprintf("result/%08d", n)
}

// op draws turn i, which must be the turn after m's: half status writes to a
// desktop, three in ten new results, one in ten deletes of an older result,
// and lobby writes otherwise, including a delete whose result is gone.
func (m *parityModel) op(i int) parityOp {
	// Draw the kind from the seed and the turn alone.
	rng := rand.New(rand.NewPCG(m.wseed, uint64(i))) //nolint:gosec // a fixed workload.
	r := rng.IntN(10)
	switch {
	case r < 5:
		d := rng.IntN(m.desktops)
		return parityOp{kind: parityWrite, key: fmt.Sprintf("desktop/%06d", d), body: ampBody("desktop", d, i, 600)}
	case r < 8:
		n := m.seed + i
		return parityOp{kind: parityResult, key: resultKey(n), body: ampBody("result", n, 0, 512), n: n}
	}

	// Delete a recent result or any result, when it still exists.
	if r == 8 {
		first := m.desktops + parityLobbies
		n := m.seed + i - 1 - rng.IntN(40)
		if rng.IntN(2) == 0 {
			n = first + rng.IntN(m.seed+i-first)
		}
		if _, ok := m.bodies[resultKey(n)]; ok && n >= first {
			return parityOp{kind: parityDelete, key: resultKey(n)}
		}
	}

	// Write a lobby.
	l := rng.IntN(parityLobbies)
	return parityOp{kind: parityWrite, key: fmt.Sprintf("lobby/%04d", l), body: ampBody("lobby", l, i, 900)}
}

// apply applies op as turn i.
func (m *parityModel) apply(i int, op parityOp) {
	if op.kind == parityDelete {
		delete(m.bodies, op.key)
	} else {
		m.bodies[op.key] = op.body
	}
	m.turn = i
}

// advance applies the turns after m's through turn.
func (m *parityModel) advance(turn int) {
	for i := m.turn + 1; i <= turn; i++ {
		m.apply(i, m.op(i))
	}
}

// applyParityOp writes op to the World.
func applyParityOp(ctx context.Context, ws *world_block.WorldState, op parityOp, desktops int) error {
	switch op.kind {
	case parityResult:
		return putResult(ctx, ws, op.n, desktops)
	case parityDelete:
		found, err := ws.DeleteObject(ctx, op.key)
		if err == nil && !found {
			err = fmt.Errorf("delete %s: not found", op.key)
		}
		return err
	default:
		_, err := putAmpObject(ctx, ws, op.key, op.body)
		return err
	}
}

// seedParityWorld writes m's seed to w in commits of 500 objects.
func seedParityWorld(ctx context.Context, t *testing.T, w *ampWorld, m *parityModel) {
	for start := 0; start < m.seed; start += 500 {
		end := min(start+500, m.seed)
		if err := w.commit(ctx, func(ctx context.Context, ws *world_block.WorldState) error {
			// Write this commit's slice of the seed.
			for i := start; i < end; i++ {
				if err := seedObject(ctx, ws, i, m.desktops, parityLobbies); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// parityKill is when the parent kills the child, relative to its target turn.
type parityKill int

const (
	// killAtBegin kills as the child reports beginning the turn's commit.
	killAtBegin parityKill = iota
	// killInCommit kills a few milliseconds into the commit.
	killInCommit
	// killAfterAck kills as the child reports the commit returned.
	killAfterAck
)

// String names the kill point.
func (k parityKill) String() string {
	switch k {
	case killAtBegin:
		return "begin"
	case killInCommit:
		return "in-commit"
	case killAfterAck:
		return "after-ack"
	}
	return "unknown"
}

// runParityCrash seeds a World, then kills a writer child at a random turn
// each round, reopens the Volume in this process, and checks it before and
// after collecting everything the collector can free.
func runParityCrash(t *testing.T, kind string) {
	// Seed the World and record the head's seqno before the first turn.
	ctx := context.Background()
	dir := t.TempDir()
	path := parityPath(dir, kind)
	wseed := uint64(envInt(parityEnv+"_WSEED", 1))
	m := newParityModel(envInt(parityEnv+"_SEED", 2000), wseed)
	w := openAmpWorld(ctx, t, kind, path, parityOptions())
	seedParityWorld(ctx, t, w, m)

	// Record the head's seqno. A turn's commit advances it by the changes the
	// turn makes, so each round maps seqnos to turns from the child's reports.
	seq, err := w.engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	w.close()

	// Kill a child each round, then recover and check the Volume.
	rng := rand.New(rand.NewPCG(wseed, 99)) //nolint:gosec // a fixed schedule.
	var freed uint64
	for round := range envInt(parityEnv+"_ROUNDS", 8) {
		kill := parityKill(rng.IntN(3))
		target := m.turn + 1 + rng.IntN(60)
		r := runParityChildRound(t, kind, dir, m, seq, target, kill, rng)
		opts, sweep := quietParityOptions(), "quiet"
		if round%2 == 1 {
			opts, sweep = parityOptions(), "sweeping"
		}
		label := fmt.Sprintf("round %d kill %s at turn %d, %s", round, kill, target, sweep)
		var f uint64
		seq, f = recoverParity(ctx, t, kind, path, m, r, opts, label)
		if sweep == "quiet" {
			freed += f
		}
	}
	if freed == 0 {
		t.Fatal("no quiet round's collection freed a block, so the check did not cover frees")
	}
}

// parityRound is what a killed child reported: the last turn it acknowledged
// with the head's seqno after it, and the last turn it began.
type parityRound struct {
	// acked is the last acknowledged turn and ackedSeq the seqno after it.
	acked    int
	ackedSeq uint64
	// begun is the last turn the child began.
	begun int
}

// runParityChildRound starts a writer child from m's turn at the head seqno
// seq, kills it at target at the kill point, and returns what it reported.
func runParityChildRound(t *testing.T, kind, dir string, m *parityModel, seq uint64, target int, kill parityKill, rng *rand.Rand) parityRound {
	// Start the child with its stdout piped.
	cmd := exec.Command(os.Args[0], "-test.run=^TestVolumeParity$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		parityChildEnv+"=1",
		parityEnv+"_VOLUME="+kind,
		parityEnv+"_DIR="+dir,
		parityEnv+"_SEED="+strconv.Itoa(m.seed),
		parityEnv+"_WSEED="+strconv.FormatUint(m.wseed, 10),
		parityEnv+"_START="+strconv.Itoa(m.turn),
		parityEnv+"_SEQ="+strconv.FormatUint(seq, 10),
	)
	var diag strings.Builder
	cmd.Stderr = &diag
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Read the child's reports, kill it at the target, and read what it
	// reported before it died.
	r := parityRound{acked: m.turn, ackedSeq: seq, begun: m.turn}
	killed, ended := false, false
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 || f[0] != "PARITY" {
			ended = ended || (len(f) == 2 && f[0] == "PARITY" && f[1] == "END")
			diag.WriteString(sc.Text() + "\n")
			continue
		}
		n, _ := strconv.Atoi(f[2])
		if f[1] == "B" {
			r.begun = n
		} else if len(f) == 4 {
			r.acked = n
			r.ackedSeq, _ = strconv.ParseUint(f[3], 10, 64)
		}
		if killed || n != target || (f[1] == "B") != (kill == killAtBegin || kill == killInCommit) {
			continue
		}
		if kill == killInCommit {
			time.Sleep(time.Duration(rng.IntN(8000)) * time.Microsecond)
		}
		_ = cmd.Process.Kill()
		killed = true
	}

	// Require the child to have died by the kill, not by a failure.
	_ = cmd.Wait()
	if !killed || ended {
		t.Fatalf("child ended without the kill at turn %d (acked %d, begun %d):\n%s", target, r.acked, r.begun, diag.String())
	}
	return r
}

// runParityChild is the writer child: it replays the model to its start turn,
// opens the World, and commits turns, reporting each before it commits and
// after the commit returns, until the parent kills it.
func runParityChild(t *testing.T) {
	// Rebuild the model at the start turn.
	ctx := context.Background()
	kind := os.Getenv(parityEnv + "_VOLUME")
	start := envInt(parityEnv+"_START", 0)
	m := newParityModel(envInt(parityEnv+"_SEED", 0), uint64(envInt(parityEnv+"_WSEED", 1)))
	m.advance(start)
	last, _ := strconv.ParseUint(os.Getenv(parityEnv+"_SEQ"), 10, 64)

	// Open the World and require the head the parent recovered.
	w := openAmpWorld(ctx, t, kind, parityPath(os.Getenv(parityEnv+"_DIR"), kind), parityOptions())
	defer w.close()
	if seq, err := w.engine.GetSeqno(ctx); err != nil || seq != last {
		t.Fatalf("child opened at seqno %d, want %d: %v", seq, last, err)
	}

	// Commit turns, reporting each, until killed.
	for i := start + 1; i <= start+1000; i++ {
		op := m.op(i)
		fmt.Printf("PARITY B %d\n", i)
		if err := w.commit(ctx, func(ctx context.Context, ws *world_block.WorldState) error {
			return applyParityOp(ctx, ws, op, m.desktops)
		}); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		seq, err := w.engine.GetSeqno(ctx)
		if err != nil || seq <= last {
			t.Fatalf("turn %d committed at seqno %d, want past %d: %v", i, seq, last, err)
		}
		last = seq
		m.apply(i, op)
		fmt.Printf("PARITY C %d %d\n", i, seq)
	}
	fmt.Println("PARITY END")
}

// recoverParity reopens the Volume after a kill, requires the head at the
// last acknowledged turn or the one turn begun after it, advances m to it,
// and checks the World and every named block before and after collecting to
// the end, opening the Volume with opts. It returns the head's seqno and how
// many fewer blocks the walk read after the collection. With the sweep off,
// that is what the collection freed. With it on, the walks run beside its
// frees.
func recoverParity(ctx context.Context, t *testing.T, kind, path string, m *parityModel, r parityRound, opts ampOptions, label string) (uint64, uint64) {
	// Measure what the open replays, then time the open.
	replay := fileSize(t, path)
	if kind == "sqlite" {
		replay = fileSize(t, path+"-wal")
	}
	opened := time.Now()
	w := openAmpWorld(ctx, t, kind, path, opts)
	defer w.close()
	took := time.Since(opened)

	// Require the head at the last acknowledged turn, or past it at the one
	// turn the child began after it. The World check below then requires the
	// head to hold exactly that turn.
	seq, err := w.engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	turn := r.acked
	if seq != r.ackedSeq {
		turn = r.begun
		if seq < r.ackedSeq || r.begun != r.acked+1 {
			t.Fatalf("%s: recovered seqno %d, acknowledged turn %d at %d, begun %d", label, seq, r.acked, r.ackedSeq, r.begun)
		}
	}
	m.advance(turn)

	// Check the recovered World and blocks, collect everything the
	// collector can free, and check them again.
	v := w.tb.Volume.(*volume_kvtx.Volume)
	checkParityWorld(ctx, t, w, m, label+" recovered")
	read := checkParityBlocks(ctx, t, v, label+" recovered")
	freed := collectParity(ctx, t, v)
	checkParityWorld(ctx, t, w, m, label+" collected")
	after := checkParityBlocks(ctx, t, v, label+" collected")
	t.Logf("%s: acked %d begun %d recovered %d; open %v replaying %d KiB; blocks %d, freed %d, then %d",
		label, r.acked, r.begun, turn, took.Round(time.Millisecond), replay>>10, read, freed, after)
	return seq, uint64(max(int64(read)-int64(after), 0))
}

// fileSize is the length of the file at path, or zero when it is absent.
func fileSize(t *testing.T, path string) int64 {
	// Stat the file, counting an absent one as empty.
	fi, err := os.Stat(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// checkParityWorld requires the World at the head to equal m: the same
// objects with the same bodies, each live result's three quads, and no
// result quads beyond the live results'.
func checkParityWorld(ctx context.Context, t *testing.T, w *ampWorld, m *parityModel, label string) {
	// Read the head in one transaction and list its objects.
	tx, err := w.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	var keys []string
	it := tx.IterateObjects(ctx, "", false)
	for it.Next() {
		keys = append(keys, it.Key())
	}
	err = it.Err()
	it.Close()

	// Require exactly the model's objects.
	want := make([]string, 0, len(m.bodies))
	for k := range m.bodies {
		want = append(want, k)
	}
	slices.Sort(want)
	if err != nil || !slices.Equal(keys, want) {
		t.Fatalf("%s: World holds %d objects, model %d: %v", label, len(keys), len(want), err)
	}

	// Read each body, and each result's quads.
	results := 0
	for _, key := range keys {
		checkParityObject(ctx, t, tx, m, key, label)
		if strings.HasPrefix(key, "result/") {
			results++
		}
	}

	// Require no type quad left by a deleted result.
	quads, err := tx.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", "<type>", "type/result", ""), 0)
	if err != nil || len(quads) != results {
		t.Fatalf("%s: %d result type quads for %d results: %v", label, len(quads), results, err)
	}
}

// checkParityObject requires the object at key to hold m's body, and a
// result its three quads.
func checkParityObject(ctx context.Context, t *testing.T, ws world.WorldState, m *parityModel, key, label string) {
	// Read the body.
	body, obj, err := world.LookupObject[block_mock.Example](ctx, ws, key)
	world.ReleaseObjectState(obj)
	if err != nil || body.GetMsg() != m.bodies[key] {
		t.Fatalf("%s: object %s reads %.40q, want %.40q: %v", label, key, body.GetMsg(), m.bodies[key], err)
	}
	if !strings.HasPrefix(key, "result/") {
		return
	}

	// Read the quads.
	n, _ := strconv.Atoi(strings.TrimPrefix(key, "result/"))
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(key, "", "", ""), 0)
	if err != nil || len(quads) != 3 {
		t.Fatalf("%s: result %s has %d quads, want 3: %v", label, key, len(quads), err)
	}
	player := world.NewGraphQuadWithKeys(key, "<player>", fmt.Sprintf("desktop/%06d", n*7919%m.desktops), "")
	if !slices.ContainsFunc(quads, func(q world.GraphQuad) bool { return q.GetObj() == player.GetObj() }) {
		t.Fatalf("%s: result %s lost its player quad", label, key)
	}
}

// checkParityBlocks runs the Volume's streaming audit, reading every named
// block's bytes against its ref, requires no unreadable block, absent listed
// block or hole candidate, and returns the blocks it read. A failed check
// lets the caller go on, so the next walk shows whether collection or the
// next round clears it.
func checkParityBlocks(ctx context.Context, t *testing.T, v *volume_kvtx.Volume, label string) uint64 {
	// Walk every named block in a scratch store of the walk's own.
	res, err := v.AuditWalk(ctx, store_kvtx_inmem.NewStore(), block_gc.WalkOptions{Run: label, Delay: -1, ReadBytes: true})
	if err != nil {
		t.Fatalf("%s: audit walk: %v", label, err)
	}
	c := res.Counts
	if res.Unreadable != 0 || c.GetListedAbsent() != 0 || c.GetCandidates() != 0 || c.GetUndercount() != 0 {
		t.Errorf("%s: audit walk found %d unreadable, %d listed absent, %d candidates, %d undercounted (samples %v %v %v)",
			label, res.Unreadable, c.GetListedAbsent(), c.GetCandidates(), c.GetUndercount(),
			res.UnreadableSample, res.ListedAbsentSample, res.UndercountSample)
	}
	return res.BlocksRead
}

// collectParity adopts the Volume, waits out the grace, and collects until
// no work is left, returning the blocks freed.
func collectParity(ctx context.Context, t *testing.T, v *volume_kvtx.Volume) uint64 {
	// Adopt, or wait for the background adoption, then let every down age.
	if _, err := v.Adopt(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(parityGrace + 100*time.Millisecond)

	// Collect to the end.
	var freed uint64
	for {
		res, err := v.Collect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		freed += res.Freed
		if !res.More {
			return freed
		}
	}
}

// runParityCost runs turns on a fresh World with the collector freeing under
// the writer, then collects to the end, runs the Volume's maintenance and
// closes it, and reports the process's bytes per turn through each step, the
// writer's latency and the file's size.
func runParityCost(t *testing.T, kind string) {
	// Seed the World.
	ctx := context.Background()
	path := parityPath(t.TempDir(), kind)
	m := newParityModel(envInt(parityEnv+"_SEED", 2000), uint64(envInt(parityEnv+"_WSEED", 1)))
	w := openAmpWorld(ctx, t, kind, path, parityOptions())
	closed := false
	defer func() {
		if !closed {
			w.close()
		}
	}()
	seedParityWorld(ctx, t, w, m)
	v := w.tb.Volume.(*volume_kvtx.Volume)
	if _, err := v.Adopt(ctx); err != nil {
		t.Fatal(err)
	}

	// Run the turns, timing each.
	turns := envInt(parityEnv+"_TURNS", 2000)
	flows := w.tb.Volume.(volume.FlowReporter)
	startFlows := flows.GetFlows()
	before := readIOBytes(t)
	lat := make([]time.Duration, 0, turns)
	started := time.Now()
	for i := 1; i <= turns; i++ {
		op := m.op(i)
		t0 := time.Now()
		if err := w.commit(ctx, func(ctx context.Context, ws *world_block.WorldState) error {
			return applyParityOp(ctx, ws, op, m.desktops)
		}); err != nil {
			t.Fatal(err)
		}
		lat = append(lat, time.Since(t0))
		m.apply(i, op)
	}
	took := time.Since(started)
	ran := readIOBytes(t)

	// Collect what is left, run maintenance, and close.
	freed := collectParity(ctx, t, v)
	if err := v.Maintenance(ctx); err != nil {
		t.Fatal(err)
	}
	collected := readIOBytes(t)
	endFlows := flows.GetFlows()
	checkParityWorld(ctx, t, w, m, "cost run")
	checkParityBlocks(ctx, t, v, "cost run")
	size := fileSize(t, path)
	w.close()
	closed = true
	end := readIOBytes(t)

	// Report.
	n := float64(turns)
	perTurn := func(a, b ioBytes) float64 { return float64(b.physical-a.physical) / n / 1024 }
	slices.Sort(lat)
	t.Logf("volume=%s turns=%d seed=%d took=%v (%.2f ms/turn)", kind, turns, m.seed, took.Round(time.Millisecond), float64(took.Microseconds())/n/1000)
	t.Logf("turn latency under collection: p50 %v p99 %v max %v", lat[len(lat)/2], lat[len(lat)*99/100], lat[len(lat)-1])
	t.Logf("physical writes: %.1f KiB/turn turns, %.1f with collection and maintenance, %.1f with close; logical %.1f KiB/turn in all",
		perTurn(before, ran), perTurn(before, collected), perTurn(before, end), float64(end.logical-before.logical)/n/1024)
	t.Logf("final collection freed %d blocks; file %d KiB before close, %d KiB after", freed, size>>10, fileSize(t, path)>>10)
	for i, v := range endFlows.Values {
		var b volume.ValueFlow
		if i < len(startFlows.Values) {
			b = startFlows.Values[i]
		}
		t.Logf("family %-8s written %.1f KiB/turn freed %.1f KiB/turn", v.Family, float64(v.Written-b.Written)/n/1024, float64(v.Freed-b.Freed)/n/1024)
	}
}
