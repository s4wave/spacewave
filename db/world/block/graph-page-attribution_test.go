package world_block_test

import (
	"context"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// TestGraphPageAttribution measures per-quad and per-commit graph page writes
// attributed to each Cayley KV key family (standalone and leave-one-out
// marginal cost) and compares checkpoint windows across CAYLEY_KV, NODE_GRAPH,
// and PAGE_TREE formats. Set GRAPH_PAGE_ATTRIBUTION=1 to run.
func TestGraphPageAttribution(t *testing.T) {
	// Skip unless explicitly requested.
	if os.Getenv("GRAPH_PAGE_ATTRIBUTION") == "" {
		t.Skip("set GRAPH_PAGE_ATTRIBUTION=1 to measure")
	}
	objects, _ := strconv.Atoi(os.Getenv("GRAPH_PAGE_ATTRIBUTION_OBJECTS"))
	if objects == 0 {
		objects = 20000
	}
	ctx := t.Context()

	// Seed one 20k-object CAYLEY_KV World for exact key-family attribution.
	le := logrus.NewEntry(logrus.New())
	tbed, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tbed.Release()
	baseHead := seedAttributionWorld(ctx, t, tbed, le, world_block.WorldFormat_WORLD_FORMAT_CAYLEY_KV, objects)

	// Measure per-quad and 5-quad-commit attribution by key family.
	cases := []struct {
		name  string
		edges int
		apply func(ctx context.Context, ws world.WorldState) error
	}{
		{
			name:  "add_1quad_1new_node_type_edge",
			edges: 1,
			apply: func(ctx context.Context, ws world.WorldState) error {
				key := "bench/attr/new-obj-type"
				createWorldWriteBenchObject(ctx, t, ws, key)
				return ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, worldSeedTypePred, worldSeedTypeKey(0), ""))
			},
		},
		{
			name:  "add_1quad_0new_nodes_result_player",
			edges: 1,
			apply: func(ctx context.Context, ws world.WorldState) error {
				s := worldSeedObjectKey(worldSeedPick(42))
				o := worldSeedObjectKey(worldSeedPick(4242))
				return ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(s, "<bench/result-player>", o, ""))
			},
		},
		{
			name:  "del_1quad_0reclaimed_nodes",
			edges: 1,
			apply: func(ctx context.Context, ws world.WorldState) error {
				s := worldSeedObjectKey(100)
				return ws.DeleteGraphQuad(ctx, world.NewGraphQuadWithKeys(s, worldSeedTypePred, worldSeedTypeKey(100%worldSeedTypes), ""))
			},
		},
		{
			name:  "del_1quad_1reclaimed_node",
			edges: 1,
			apply: func(ctx context.Context, ws world.WorldState) error {
				s := worldSeedObjectKey(objects - 1)
				if err := ws.DeleteGraphQuad(ctx, world.NewGraphQuadWithKeys(s, worldSeedTypePred, worldSeedTypeKey((objects-1)%worldSeedTypes), "")); err != nil {
					return err
				}
				return ws.DeleteGraphQuad(ctx, world.NewGraphQuadWithKeys(s, worldSeedParentPred, worldSeedObjectKey((objects-1)/2), ""))
			},
		},
		{
			name:  "steady19_5edge_commit",
			edges: 5,
			apply: func(ctx context.Context, ws world.WorldState) error {
				// 1 new result (type + host-result + result-player), 1 new movement blob (type), 1 command-open edge.
				host := worldSeedObjectKey(worldSeedPick(1001))
				player := worldSeedObjectKey(worldSeedPick(77))
				resKey := host + "/attempts/attr-1"
				createWorldWriteBenchObject(ctx, t, ws, resKey)
				movKey := host + "/movement/attr-1"
				createWorldWriteBenchObject(ctx, t, ws, movKey)
				for _, q := range []world.GraphQuad{
					world.NewGraphQuadWithKeys(resKey, worldSeedTypePred, worldSeedTypeKey(0), ""),
					world.NewGraphQuadWithKeys(host, "<bench/host-result>", resKey, ""),
					world.NewGraphQuadWithKeys(resKey, "<bench/result-player>", player, ""),
					world.NewGraphQuadWithKeys(movKey, worldSeedTypePred, worldSeedTypeKey(1), ""),
					world.NewGraphQuadWithKeys(player, "<bench/command-open>", graphRewriteLobby(1), ""),
				} {
					if err := ws.SetGraphQuad(ctx, q); err != nil {
						return err
					}
				}
				return nil
			},
		},
	}

	// Capture the base graph key map once for diffing each case.
	baseKV := readKVAtHead(ctx, t, tbed, le, baseHead)
	t.Logf("=== PART 1: CAYLEY_KV PER-KEY-FAMILY ATTRIBUTION (objects=%d, total_graph_keys=%d) ===", objects, len(baseKV))
	families := []string{"m/horizon", "m/size", "l", "v", "n", "sp", "ops"}
	for _, tc := range cases {
		// Run the real World operation on a fresh PendingStore to capture exact KV diff and real pages.
		puts, dels, realPages, realBytes, byLevel := captureWorldOpGraphDiff(ctx, t, tbed, le, baseHead, baseKV, tc.apply)
		fullPages, fullBytes := measureKVDiffPages(ctx, t, tbed, le, baseHead, puts, dels)
		t.Logf("\n--- CASE %s (edges=%d, kv_puts=%d, kv_dels=%d) ---", tc.name, tc.edges, len(puts), len(dels))
		t.Logf("  real_op:     pages=%d bytes=%d (%.1f pages/edge, %.1f KB/edge) levels=%s",
			realPages, realBytes, float64(realPages)/float64(tc.edges), float64(realBytes)/float64(tc.edges)/1024, formatLevels(byLevel))
		t.Logf("  replay_full: pages=%d bytes=%d (%.1f pages/edge, %.1f KB/edge)",
			fullPages, fullBytes, float64(fullPages)/float64(tc.edges), float64(fullBytes)/float64(tc.edges)/1024)

		// Measure standalone and leave-one-out marginal pages/bytes for each key family.
		for _, fam := range families {
			onlyPuts, onlyDels := filterKVDiff(puts, dels, func(k string) bool { return attrKeyFamily(k) == fam })
			if len(onlyPuts) == 0 && len(onlyDels) == 0 {
				continue
			}
			soloPages, soloBytes := measureKVDiffPages(ctx, t, tbed, le, baseHead, onlyPuts, onlyDels)
			withoutPuts, withoutDels := filterKVDiff(puts, dels, func(k string) bool { return attrKeyFamily(k) != fam })
			woPages, woBytes := measureKVDiffPages(ctx, t, tbed, le, baseHead, withoutPuts, withoutDels)
			margPages := fullPages - woPages
			margBytes := fullBytes - woBytes
			t.Logf("  family=%-9s keys=%d (put=%d del=%d) | standalone=%2d pg %6d B | marginal_saved=%2d pg %6d B (%.1f%% bytes)",
				fam, len(onlyPuts)+len(onlyDels), len(onlyPuts), len(onlyDels),
				soloPages, soloBytes, margPages, margBytes, 100*float64(margBytes)/float64(max(fullBytes, 1)))
		}

		// Measure combined hypothetical eliminations.
		combos := []struct {
			label string
			drop  map[string]bool
		}{
			{"drop(m/size+n)", map[string]bool{"m/size": true, "n": true}},
			{"drop(l)", map[string]bool{"l": true}},
			{"drop(m/size+n+l)", map[string]bool{"m/size": true, "n": true, "l": true}},
		}
		for _, cb := range combos {
			woPuts, woDels := filterKVDiff(puts, dels, func(k string) bool { return !cb.drop[attrKeyFamily(k)] })
			woPages, woBytes := measureKVDiffPages(ctx, t, tbed, le, baseHead, woPuts, woDels)
			savedP := fullPages - woPages
			savedB := fullBytes - woBytes
			t.Logf("  combo=%-16s remaining=%2d pg %6d B | saved=%2d pg %6d B (%.1f%% bytes)",
				cb.label, woPages, woBytes, savedP, savedB, 100*float64(savedB)/float64(max(fullBytes, 1)))
		}
	}

	// Part 2: Compare formats and checkpoint windows on the steady19-shaped workload.
	t.Logf("\n=== PART 2: FORMAT x CHECKPOINT WINDOW MATRIX (steady19 mix, 117 ops, ~247 edges, objects=%d) ===", objects)
	formats := []struct {
		name string
		fmt  world_block.WorldFormat
	}{
		{"CAYLEY_KV", world_block.WorldFormat_WORLD_FORMAT_CAYLEY_KV},
		{"NODE_GRAPH", world_block.WorldFormat_WORLD_FORMAT_NODE_GRAPH},
		{"PAGE_TREE", world_block.WorldFormat_WORLD_FORMAT_PAGE_TREE},
	}
	windows := []int{2, 3, 14, 32, 64}
	for _, f := range formats {
		head := baseHead
		if f.fmt != world_block.WorldFormat_WORLD_FORMAT_CAYLEY_KV {
			head = seedAttributionWorld(ctx, t, tbed, le, f.fmt, objects)
		}
		for _, win := range windows {
			roots, edges, gPages, gBytes, allBytes := runSteady19Window(ctx, t, tbed, le, head, win)
			t.Logf("  format=%-10s window=%2d roots=%2d edges=%3d | graph_pages=%4d (%.2f/edge) graph_bytes=%7.1f KB (%.1f KB/edge, %.1f KB/root) | all_bytes=%7.1f KB",
				f.name, win, roots, edges,
				gPages, float64(gPages)/float64(edges),
				float64(gBytes)/1024, float64(gBytes)/float64(edges)/1024, float64(gBytes)/float64(roots)/1024,
				float64(allBytes)/1024)
		}
	}
}

// seedAttributionWorld builds a seeded World with objects and lobbies in format.
func seedAttributionWorld(
	ctx context.Context,
	t *testing.T,
	tbed *testbed.Testbed,
	le *logrus.Entry,
	format world_block.WorldFormat,
	objects int,
) *bucket.ObjectRef {
	t.Helper()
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
		// Pre-seed predicates so single-quad cases measure steady-state existing predicates.
		s0, s1 := graphRewriteLobby(0), graphRewriteLobby(1)
		for _, pred := range []string{"<bench/host-result>", "<bench/result-player>", "<bench/command-open>"} {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(s0, pred, s1, "")); err != nil {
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
	return head
}

// readKVAtHead reads the full graph key map at head.
func readKVAtHead(ctx context.Context, t *testing.T, tbed *testbed.Testbed, le *logrus.Entry, head *bucket.ObjectRef) map[string]string {
	t.Helper()
	ocs, err := tbed.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ocs.Release()
	h := head.CloneVT()
	h.BucketId = tbed.BucketId
	cursor := ocs.Rebind(ctx, ocs.GetBlockStore(), h, ocs.GetOpArgs(), nil)
	defer cursor.Release()
	eng, err := world_block.NewEngine(ctx, le, cursor, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	return graphRewriteKeys(ctx, t, eng)
}

// captureWorldOpGraphDiff runs fn on a fresh PendingStore rooted at baseHead,
// returning the exact graph KV diff and stored graph page counts.
func captureWorldOpGraphDiff(
	ctx context.Context,
	t *testing.T,
	tbed *testbed.Testbed,
	le *logrus.Entry,
	baseHead *bucket.ObjectRef,
	baseKV map[string]string,
	fn func(ctx context.Context, ws world.WorldState) error,
) (map[string][]byte, []string, int64, int64, map[int]int64) {
	t.Helper()
	ocs, err := tbed.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ocs.Release()
	stored := &storedBatchStore{StoreOps: ocs.GetBlockStore()}
	pages := block.NewPendingStore(stored, 1<<30)
	h := baseHead.CloneVT()
	h.BucketId = tbed.BucketId
	cursor := ocs.Rebind(ctx, pages, h, ocs.GetOpArgs(), nil)
	defer cursor.Release()
	eng, err := world_block.NewEngine(ctx, le, cursor, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	if err := seedWorldTx(ctx, eng, func(ws world.WorldState) error {
		return fn(ctx, ws)
	}); err != nil {
		t.Fatal(err)
	}
	var counts world_block.PageCounts
	root := eng.GetRootRef().GetRootRef()
	if err := world_block.WalkUnflushedPages(ctx, pages, cursor.GetTransformer(), []*block.BlockRef{root}, counts.Add); err != nil {
		t.Fatal(err)
	}
	afterKV := graphRewriteKeys(ctx, t, eng)
	puts := make(map[string][]byte)
	var dels []string
	for k, v := range afterKV {
		if old, ok := baseKV[k]; !ok || old != v {
			puts[k] = []byte(v)
		}
	}
	for k := range baseKV {
		if _, ok := afterKV[k]; !ok {
			dels = append(dels, k)
		}
	}
	slices.Sort(dels)
	var gPages, gBytes int64
	byLevel := make(map[int]int64)
	for pk, n := range counts.Snapshot() {
		if pk.Tree == world_block.PageTreeGraph {
			gPages += int64(n.Pages)
			gBytes += n.Bytes
			byLevel[pk.Level] += int64(n.Pages)
		}
	}
	return puts, dels, gPages, gBytes, byLevel
}

// measureKVDiffPages applies puts and dels directly to the graph Okra tree at
// baseHead and counts the resulting unflushed graph pages and bytes.
func measureKVDiffPages(
	ctx context.Context,
	t *testing.T,
	tbed *testbed.Testbed,
	le *logrus.Entry,
	baseHead *bucket.ObjectRef,
	puts map[string][]byte,
	dels []string,
) (int64, int64) {
	t.Helper()
	if len(puts) == 0 && len(dels) == 0 {
		return 0, 0
	}
	ocs, err := tbed.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ocs.Release()
	stored := &storedBatchStore{StoreOps: ocs.GetBlockStore()}
	pages := block.NewPendingStore(stored, 1<<30)
	h := baseHead.CloneVT()
	h.BucketId = tbed.BucketId
	cursor := ocs.Rebind(ctx, pages, h, ocs.GetOpArgs(), nil)
	defer cursor.Release()
	eng, err := world_block.NewEngine(ctx, le, cursor, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	if err := world_block.ApplyGraphKVDiffForTest(ctx, eng, puts, dels); err != nil {
		t.Fatal(err)
	}
	var counts world_block.PageCounts
	root := eng.GetRootRef().GetRootRef()
	if err := world_block.WalkUnflushedPages(ctx, pages, cursor.GetTransformer(), []*block.BlockRef{root}, counts.Add); err != nil {
		t.Fatal(err)
	}
	var gPages, gBytes int64
	for pk, n := range counts.Snapshot() {
		if pk.Tree == world_block.PageTreeGraph {
			gPages += int64(n.Pages)
			gBytes += n.Bytes
		}
	}
	return gPages, gBytes
}

// attrKeyFamily maps a Cayley flat KV key to its key family label.
func attrKeyFamily(k string) string {
	switch {
	case k == "m/horizon":
		return "m/horizon"
	case k == "m/size":
		return "m/size"
	case strings.HasPrefix(k, "m/"):
		return "m"
	case strings.HasPrefix(k, "l/"):
		return "l"
	case strings.HasPrefix(k, "v/"):
		return "v"
	case strings.HasPrefix(k, "n/"):
		return "n"
	case strings.HasPrefix(k, "sp/"):
		return "sp"
	case strings.HasPrefix(k, "ops/"):
		return "ops"
	default:
		return graphRewriteBucket(k)
	}
}

// filterKVDiff returns the subset of puts and dels matching keep.
func filterKVDiff(puts map[string][]byte, dels []string, keep func(string) bool) (map[string][]byte, []string) {
	p := make(map[string][]byte)
	for k, v := range puts {
		if keep(k) {
			p[k] = v
		}
	}
	var d []string
	for _, k := range dels {
		if keep(k) {
			d = append(d, k)
		}
	}
	return p, d
}

// formatLevels formats a level->pages map concisely.
func formatLevels(m map[int]int64) string {
	lvls := slices.Sorted(maps.Keys(m))
	parts := make([]string, len(lvls))
	for i, l := range lvls {
		parts[i] = "L" + strconv.Itoa(l) + "=" + strconv.FormatInt(m[l], 10)
	}
	return strings.Join(parts, " ")
}

// runSteady19Window replays a 117-op, ~247-edge steady19-shaped Hyperline mix
// storing a root every window ops, returning roots, edges, graph pages/bytes,
// and total bytes across all trees.
func runSteady19Window(
	ctx context.Context,
	t *testing.T,
	tbed *testbed.Testbed,
	le *logrus.Entry,
	baseHead *bucket.ObjectRef,
	window int,
) (int, int, int64, int64, int64) {
	t.Helper()
	ocs, err := tbed.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ocs.Release()
	stored := &storedBatchStore{StoreOps: ocs.GetBlockStore()}
	pages := block.NewPendingStore(stored, 1<<30)
	h := baseHead.CloneVT()
	h.BucketId = tbed.BucketId
	cursor := ocs.Rebind(ctx, pages, h, ocs.GetOpArgs(), nil)
	defer cursor.Release()
	eng, err := world_block.NewEngine(ctx, le, cursor, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	// Replay 117 ops mirroring steady19:
	// - 45 new course results (spread across 29 accept-results ops: 16 ops with 2 results, 13 with 1)
	//   -> 45 type + 45 host-result + 45 result-player = 135 edges
	// - 64 new movement/event objects across 28 ops -> 64 type edges
	// - 60 other ops (report-host, commands, status bumps) with ~48 misc edges (command-open/recent, lobby)
	// Total = 117 ops, 247 changed edges.
	const totalOps = 117
	var counts world_block.PageCounts
	roots := 0
	edges := 0
	resIdx := 0
	movIdx := 0
	for op := range totalOps {
		if err := seedWorldTx(ctx, eng, func(ws world.WorldState) error {
			switch {
			case op%4 == 0 && resIdx < 45:
				// 1 or 2 new course results per accept-results op.
				nRes := 1
				if resIdx+1 < 45 && op%8 == 0 {
					nRes = 2
				}
				for range nRes {
					host := worldSeedObjectKey(worldSeedPick(1000 + resIdx%8))
					player := worldSeedObjectKey(worldSeedPick(200 + resIdx))
					key := host + "/results/" + strconv.Itoa(resIdx)
					createWorldWriteBenchObject(ctx, t, ws, key)
					for _, q := range []world.GraphQuad{
						world.NewGraphQuadWithKeys(key, worldSeedTypePred, worldSeedTypeKey(0), ""),
						world.NewGraphQuadWithKeys(host, "<bench/host-result>", key, ""),
						world.NewGraphQuadWithKeys(key, "<bench/result-player>", player, ""),
					} {
						if err := ws.SetGraphQuad(ctx, q); err != nil {
							return err
						}
					}
					edges += 3
					resIdx++
				}
			case op%4 == 1 && movIdx < 64:
				// 2 new movement/event objects with type edges.
				for range 2 {
					if movIdx >= 64 {
						break
					}
					host := worldSeedObjectKey(worldSeedPick(1000 + movIdx%8))
					key := host + "/blobs/" + strconv.Itoa(movIdx)
					createWorldWriteBenchObject(ctx, t, ws, key)
					if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, worldSeedTypePred, worldSeedTypeKey(1), "")); err != nil {
						return err
					}
					edges++
					movIdx++
				}
			case op%4 == 2:
				// 1-2 command / lobby edges.
				player := worldSeedObjectKey(worldSeedPick(500 + op))
				if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(player, "<bench/command-open>", graphRewriteLobby(op%graphRewriteLobbies), "")); err != nil {
					return err
				}
				edges++
				if op >= 10 {
					oldP := worldSeedObjectKey(worldSeedPick(500 + op - 8))
					if err := ws.DeleteGraphQuad(ctx, world.NewGraphQuadWithKeys(oldP, "<bench/command-open>", graphRewriteLobby((op-8)%graphRewriteLobbies), "")); err != nil {
						return err
					}
					edges++
				}
			default:
				// Status update without graph change (like report-host / renew).
				if err := bumpObjectRev(ctx, ws, worldSeedObjectKey(worldSeedPick(op))); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if (op+1)%window != 0 && op+1 != totalOps {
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
	}
	var gPages, gBytes, allBytes int64
	for pk, n := range counts.Snapshot() {
		allBytes += n.Bytes
		if pk.Tree == world_block.PageTreeGraph {
			gPages += int64(n.Pages)
			gBytes += n.Bytes
		}
	}
	return roots, edges, gPages, gBytes, allBytes
}
