package world_block_test

import (
	"cmp"
	"context"
	"maps"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// TestGraphPageRewrite measures the graph pages a kv World, the format be-7
// runs, stores per root under a Hyperline-shaped turn mix, by level, beside
// the graph keys each root changes. Set GRAPH_PAGE_REWRITE=1 to run it.
func TestGraphPageRewrite(t *testing.T) {
	// Read the World size, format and root window from the environment.
	if os.Getenv("GRAPH_PAGE_REWRITE") == "" {
		t.Skip("set GRAPH_PAGE_REWRITE=1 to measure")
	}
	objects, _ := strconv.Atoi(os.Getenv("GRAPH_PAGE_REWRITE_OBJECTS"))
	if objects == 0 {
		objects = 20000
	}
	format := world_block.WorldFormat_WORLD_FORMAT_CAYLEY_KV
	if os.Getenv("GRAPH_PAGE_REWRITE_FORMAT") == "node" {
		format = world_block.WorldFormat_WORLD_FORMAT_NODE_GRAPH
	}
	window, _ := strconv.Atoi(os.Getenv("GRAPH_PAGE_REWRITE_WINDOW"))
	if window == 0 {
		window = graphRewriteWindow
	}
	ctx := t.Context()

	// Seed a World of the format with the seeded benchmarks' shape.
	le := logrus.NewEntry(logrus.New())
	tbed, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tbed.Release()
	seed, err := tbed.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	btx, bcs := seed.BuildTransaction(nil)
	bcs.SetBlock(world_block.NewWorld(format, false), true)
	seedRoot, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	seed.SetRootRef(seedRoot)
	seedEng, err := world_block.NewEngine(ctx, le, seed, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedWorldTx(ctx, seedEng, func(ws world.WorldState) error {
		for i := range worldSeedTypes {
			obj, err := ws.CreateObject(ctx, worldSeedTypeKey(i), nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		for i := range graphRewriteLobbies {
			obj, err := ws.CreateObject(ctx, graphRewriteLobby(i), nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for start := 0; start < objects; start += worldSeedObjectsPerTx {
		if err := seedWorldTx(ctx, seedEng, func(ws world.WorldState) error {
			return seedWorldObjects(ctx, ws, start, min(start+worldSeedObjectsPerTx, objects))
		}); err != nil {
			t.Fatal(err)
		}
	}
	head := seedEng.GetRootRef().CloneVT()
	seedEng.Close()
	seed.Release()

	// Open an Engine on the seeded World whose writes a PendingStore keeps.
	ocs, err := tbed.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ocs.Release()
	stored := &storedBatchStore{StoreOps: ocs.GetBlockStore()}
	pages := block.NewPendingStore(stored, 1<<30)
	head.BucketId = tbed.BucketId
	cursor := ocs.Rebind(ctx, pages, head, ocs.GetOpArgs(), nil)
	defer cursor.Release()
	eng, err := world_block.NewEngine(ctx, le, cursor, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	before := graphRewriteKeys(ctx, t, eng)

	// Run the turns, storing the reached pages every window and at the end,
	// and diffing the graph keys each stored root changed.
	var counts world_block.PageCounts
	changed := make(map[string]int)
	var changedTotal int
	roots := 0
	for i := range graphRewriteTurns {
		commitWorldSeededCase(ctx, t, eng, worldSeededWriteCase{op: graphRewriteTurn}, i)
		if (i+1)%window != 0 && i+1 != graphRewriteTurns {
			continue
		}
		root := eng.GetRootRef().GetRootRef()
		if err := world_block.WalkUnflushedPages(ctx, pages, cursor.GetTransformer(), []*block.BlockRef{root}, counts.Add); err != nil {
			t.Fatal(err)
		}
		if err := pages.SetRoots(ctx, nil, []block.NamedRoot{{Name: "world", Ref: root}}); err != nil {
			t.Fatal(err)
		}
		pages.Sweep([]*block.BlockRef{root}, pages.SweepMark())
		roots++
		after := graphRewriteKeys(ctx, t, eng)
		for k, v := range after {
			if old, ok := before[k]; !ok || old != v {
				changed[graphRewriteBucket(k)]++
				changedTotal++
			}
		}
		for k := range before {
			if _, ok := after[k]; !ok {
				changed[graphRewriteBucket(k)+"(del)"]++
				changedTotal++
			}
		}
		before = after
	}

	// Open a cursor on the stored blocks alone at the final head.
	final := eng.GetRootRef().CloneVT()
	t.Logf("final head %s after %d roots", final.GetRootRef().MarshalString(), roots)
	readback, err := tbed.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer readback.Release()
	readback.SetRootRef(final.GetRootRef())

	// Read the same graph through it, so every page the head references was
	// stored, and compare the head with the one a run asks for.
	readEng, err := world_block.NewEngine(ctx, le, readback, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer readEng.Close()
	if got := graphRewriteKeys(ctx, t, readEng); !maps.Equal(got, before) {
		t.Fatalf("stored head reads %d graph keys, want %d", len(got), len(before))
	}
	if want := os.Getenv("GRAPH_PAGE_REWRITE_HEAD"); want != "" && want != final.GetRootRef().MarshalString() {
		t.Fatalf("final head %s, want %s", final.GetRootRef().MarshalString(), want)
	}

	// Log the stored pages by tree and level per root, and the changed keys.
	snap := counts.Snapshot()
	keys := slices.SortedFunc(maps.Keys(snap), func(x, y world_block.PageKey) int {
		return cmp.Or(cmp.Compare(x.Tree, y.Tree), cmp.Compare(x.Level, y.Level))
	})
	byTree := make(map[world_block.PageTree]int64)
	for _, key := range keys {
		n := snap[key]
		byTree[key.Tree] += n.Bytes
		t.Logf("tree=%s level=%d pages/root=%.2f bytes/root=%.0f avg=%.0f", key.Tree, key.Level,
			float64(n.Pages)/float64(roots), float64(n.Bytes)/float64(roots), float64(n.Bytes)/float64(max(n.Pages, 1)))
	}
	for tree, b := range byTree {
		t.Logf("tree=%s bytes/root=%.0f", tree, float64(b)/float64(roots))
	}
	t.Logf("graph keys %d, changed keys/root=%.1f", len(before), float64(changedTotal)/float64(roots))
	for _, b := range slices.Sorted(maps.Keys(changed)) {
		t.Logf("changed bucket %q: %.1f/root", b, float64(changed[b])/float64(roots))
	}
}

// The turn mix: graphRewriteTurns turns, stored every graphRewriteWindow, as
// be-7 lands one root per ~14 World revisions.
const (
	graphRewriteTurns   = 280
	graphRewriteWindow  = 14
	graphRewriteLobbies = 8
	graphRewriteMember  = "<bench/lobby-member>"
)

// graphRewriteLobby returns the key of lobby i.
func graphRewriteLobby(i int) string {
	return "bench/seeded/lobby/" + strconv.Itoa(i)
}

// graphRewriteTurn applies turn i: a status write, a lobby join, the leave of
// the join five turns back, and every fourth turn a course result.
func graphRewriteTurn(ctx context.Context, tb testing.TB, ws world.WorldState, i int) error {
	// Bump a player's status.
	player := worldSeedObjectKey(worldSeedPick(i))
	if err := bumpObjectRev(ctx, ws, player); err != nil {
		return err
	}

	// Join a lobby, and leave the one joined five turns back.
	join := world.NewGraphQuadWithKeys(player, graphRewriteMember, graphRewriteLobby(i%graphRewriteLobbies), "")
	if err := ws.SetGraphQuad(ctx, join); err != nil {
		return err
	}
	if i >= 5 {
		old := world.NewGraphQuadWithKeys(worldSeedObjectKey(worldSeedPick(i-5)), graphRewriteMember, graphRewriteLobby((i-5)%graphRewriteLobbies), "")
		if err := ws.DeleteGraphQuad(ctx, old); err != nil {
			return err
		}
	}

	// Every fourth turn, post a result under a host.
	if i%4 != 0 {
		return nil
	}
	host := worldSeedObjectKey(worldSeedPick(1000 + i%4))
	key := host + "/attempts/" + strconv.Itoa(i)
	createWorldWriteBenchObject(ctx, tb, ws, key)
	for _, q := range []world.GraphQuad{
		world.NewGraphQuadWithKeys(key, worldSeedTypePred, worldSeedTypeKey(0), ""),
		world.NewGraphQuadWithKeys(host, "<bench/host-result>", key, ""),
		world.NewGraphQuadWithKeys(key, "<bench/result-player>", player, ""),
	} {
		if err := ws.SetGraphQuad(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// graphRewriteKeys reads every graph key and value of eng's head.
func graphRewriteKeys(ctx context.Context, t *testing.T, eng *world_block.Engine) map[string]string {
	// Scan the graph tree in a read transaction on the head.
	tx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	kv, err := world_block.GraphKeyValuesForTest(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	return kv
}

// graphRewriteBucket names the Cayley bucket of a graph key: its first byte,
// or its first two for an index.
func graphRewriteBucket(k string) string {
	// Take the leading lowercase letters, up to four.
	if len(k) == 0 {
		return ""
	}
	n := 1
	for n < len(k) && n < 4 && k[n] >= 'a' && k[n] <= 'z' {
		n++
	}
	return k[:n]
}
