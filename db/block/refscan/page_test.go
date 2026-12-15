package refscan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/net/hash"
)

// scanPage is one stored page tree page.
type scanPage struct {
	// data is the page's stored bytes.
	data []byte
	// page is its typed decode.
	page *kvtx_block_pagetree.Page
	// refs are the refs the typed decode holds, in entry order.
	refs []*block.BlockRef
}

// buildScanPages stores a page tree that write fills and returns its pages,
// the top page first. It checks on the way that the scan finds the top page
// in the tree's Root.
func buildScanPages(t *testing.T, store block.StoreOps, write func(tx *kvtx_block_pagetree.Tx)) []scanPage {
	// Open a write transaction on an empty tree.
	t.Helper()
	ctx := t.Context()
	btx, cursor := block.NewTransaction(store, nil, nil, nil)
	tx, err := kvtx_block_pagetree.NewTx(ctx, cursor, nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Apply the writes and store the tree.
	write(tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	// The Root is a message, which names its top page as a BlockRef.
	rootData, found, err := store.GetBlock(ctx, rootRef)
	if err != nil || !found {
		t.Fatalf("root found=%v: %v", found, err)
	}
	hits, ok := Hits(rootData)
	if !ok || len(hits) != 1 {
		t.Fatalf("root scans to %d hits, ok=%v", len(hits), ok)
	}

	// Decode every page under the top page.
	var pages []scanPage
	pending := []*block.BlockRef{hits[0].Ref}
	for len(pending) != 0 {
		// Read the next page's bytes and decode them.
		ref := pending[0]
		pending = pending[1:]
		data, found, err := store.GetBlock(ctx, ref)
		if err != nil || !found {
			t.Fatalf("page found=%v: %v", found, err)
		}
		page := &kvtx_block_pagetree.Page{}
		if err := page.UnmarshalVT(data); err != nil {
			t.Fatal(err)
		}

		// Keep its refs in entry order, and queue its child pages.
		byID, err := page.GetBlockRefs()
		if err != nil {
			t.Fatal(err)
		}
		sp := scanPage{data: data, page: page}
		for id := uint32(1); id <= uint32(page.Len()); id++ {
			if ref := byID[id]; ref != nil {
				sp.refs = append(sp.refs, ref)
			}
		}
		if page.Level() != 0 {
			pending = append(pending, sp.refs...)
		}
		pages = append(pages, sp)
	}
	return pages
}

// scanTestValue returns n bytes that differ by seed.
func scanTestValue(n int, seed uint64) []byte {
	// Fill the value from a generator seeded by seed.
	rng := rand.New(rand.NewPCG(seed, 23))
	value := make([]byte, n)
	for i := range value {
		value[i] = byte(rng.Uint32())
	}
	return value
}

// scanSealed returns an authenticating transform under a fixed key.
func scanSealed(t *testing.T) *block_transform.Transformer {
	// Build the one encryption step under its key.
	t.Helper()
	step, err := transform_blockenc.NewBlockEnc(&transform_blockenc.Config{BlockEnc: blockenc.DefaultBlockEnc, Key: bytes.Repeat([]byte{7}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	return block_transform.NewTransformerWithSteps([]block_transform.Step{step})
}

// TestPageTreePages checks that a scan of a page tree page's bytes returns
// exactly the refs its typed decode holds, for an internal page and for a
// leaf of each value kind, and that every proof built on the scan accepts
// the page with its full list and repairs a list cut short.
func TestPageTreePages(t *testing.T) {
	// Describe one tree per kind of page, and one that mixes them.
	ctx := t.Context()
	set := func(tx *kvtx_block_pagetree.Tx, key string, value []byte) {
		if err := tx.Set(ctx, []byte(key), value); err != nil {
			t.Fatal(err)
		}
	}
	setBlock := func(store block.StoreOps, tx *kvtx_block_pagetree.Tx, key, msg string) {
		_, cursor := block.NewTransaction(store, nil, nil, nil)
		cursor.SetBlock(block_mock.NewExample(msg), true)
		if err := tx.SetCursorAtKey(ctx, []byte(key), cursor, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		// write fills the tree.
		write func(store block.StoreOps, tx *kvtx_block_pagetree.Tx)
		// level is the top page's least level, and refs the least number
		// of refs it holds. noRefs requires a top page that holds none.
		level, refs int
		noRefs      bool
		// external and blob say what the top leaf's refs are: values, and
		// values stored as Blobs.
		external, blob bool
	}{
		{name: "leaf inline", noRefs: true, write: func(_ block.StoreOps, tx *kvtx_block_pagetree.Tx) {
			set(tx, "a", []byte("inline"))
			set(tx, "b", nil)
			set(tx, "c", scanTestValue(1024, 1))
		}},
		{name: "leaf blob", refs: 2, external: true, blob: true, write: func(_ block.StoreOps, tx *kvtx_block_pagetree.Tx) {
			set(tx, "a", scanTestValue(1025, 2))
			set(tx, "b", scanTestValue(300000, 3))
			set(tx, "c", []byte("inline"))
		}},
		{name: "leaf spilled", refs: 2, external: true, blob: true, write: func(_ block.StoreOps, tx *kvtx_block_pagetree.Tx) {
			for i := range 12 {
				set(tx, fmt.Sprintf("k/%02d", i), scanTestValue(900, uint64(i)))
			}
		}},
		{name: "leaf block", refs: 3, external: true, write: func(store block.StoreOps, tx *kvtx_block_pagetree.Tx) {
			for _, key := range []string{"a", "b", "c"} {
				setBlock(store, tx, key, "block "+key)
			}
			set(tx, "d", []byte("inline"))
		}},
		{name: "leaf shared block", refs: 1, external: true, write: func(store block.StoreOps, tx *kvtx_block_pagetree.Tx) {
			for _, key := range []string{"a", "b", "c"} {
				setBlock(store, tx, key, "one block under three keys")
			}
		}},
		{name: "internal", level: 1, refs: 2, write: func(_ block.StoreOps, tx *kvtx_block_pagetree.Tx) {
			for i := range 4000 {
				set(tx, fmt.Sprintf("key/%06d", i), []byte("v"))
			}
		}},
		{name: "mixed", level: 2, refs: 2, write: func(store block.StoreOps, tx *kvtx_block_pagetree.Tx) {
			for i := range 20000 {
				key := fmt.Sprintf("key/%06d", i)
				switch i % 9 {
				case 0:
					set(tx, key, scanTestValue(700+i%300, uint64(i)))
				case 1:
					set(tx, key, scanTestValue(1100+i%900, uint64(i)))
				case 2:
					setBlock(store, tx, key, key)
				default:
					set(tx, key, []byte(key))
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Build the tree and require the page the case is about.
			store := block_mock.NewMockStore(hash.HashType_HashType_BLAKE3)
			pages := buildScanPages(t, store, func(tx *kvtx_block_pagetree.Tx) { tc.write(store, tx) })
			top := pages[0]
			if top.page.Level() < tc.level || len(top.refs) < tc.refs || tc.noRefs && len(top.refs) != 0 {
				t.Fatalf("top page has level %d and %d refs", top.page.Level(), len(top.refs))
			}
			if top.page.Level() == 0 && len(top.refs) != 0 {
				for id := uint32(1); id <= uint32(top.page.Len()); id++ {
					value, isBlob := top.page.TreeValueRef(id)
					if value && (!tc.external || isBlob != tc.blob) {
						t.Fatalf("entry %d is a value=%v, a Blob=%v", id, value, isBlob)
					}
				}
			}

			sealed := scanSealed(t)
			for i, sp := range pages {
				// The scan reads the page and returns each typed ref once,
				// in entry order, under a page path.
				hits, ok := Hits(sp.data)
				if !ok {
					t.Fatalf("page %d of level %d is opaque", i, sp.page.Level())
				}
				var once []*block.BlockRef
				for _, ref := range sp.refs {
					if !slices.ContainsFunc(once, ref.EqualsRef) {
						once = append(once, ref)
					}
				}
				if !slices.EqualFunc(HitRefs(hits), once, (*block.BlockRef).EqualsRef) {
					t.Fatalf("page %d: scan found %d refs, typed decode holds %d", i, len(hits), len(once))
				}
				for _, hit := range hits {
					if !strings.HasPrefix(hit.Path, "page.") {
						t.Fatalf("page %d: hit path %q", i, hit.Path)
					}
				}

				// The scan and the typed list agree, with nothing missed and
				// nothing extra, and the outline names the page.
				if missed, extra := Compare(sp.refs, sp.data); len(missed) != 0 || len(extra) != 0 {
					t.Fatalf("page %d: scan missed %d typed refs and found %d extra", i, len(missed), len(extra))
				}
				if shape := Shape(sp.data); !strings.HasPrefix(shape, " page") {
					t.Fatalf("page %d outlines as %q", i, shape)
				}

				// A full stored list proves with nothing outside it, and
				// a list cut short has the cut refs outside it.
				if outside, cause := Prove(sealed, hits, false, sp.refs, true); cause != "" || len(outside) != 0 {
					t.Fatalf("page %d: full list proves %d outside, cause %q", i, len(outside), cause)
				}
				cutList := once[:len(once)/2]
				outside, cause := Prove(sealed, hits, false, cutList, true)
				if cause != "" || !slices.EqualFunc(HitRefs(outside), once[len(once)/2:], (*block.BlockRef).EqualsRef) {
					t.Fatalf("page %d: cut list proves %d outside, cause %q", i, len(outside), cause)
				}

				// Under its transform the page reads the same, and Verify
				// keeps a full list and completes a cut one.
				stored, err := sealed.EncodeBlock(slices.Clone(sp.data))
				if err != nil {
					t.Fatal(err)
				}
				read, opaque, err := Read(sealed, slices.Clone(stored))
				if err != nil || opaque || len(read) != len(hits) {
					t.Fatalf("page %d: read %d hits, opaque=%v: %v", i, len(read), opaque, err)
				}
				for _, list := range [][]*block.BlockRef{once, cutList, {}} {
					refs, proved, err := Verify(ctx, sealed, stored, list, true, store.GetBlockExistsBatch)
					if err != nil || !proved {
						t.Fatalf("page %d: list of %d not proved: %v", i, len(list), err)
					}
					slices.SortFunc(refs, func(a, b *block.BlockRef) int { return strings.Compare(a.MarshalString(), b.MarshalString()) })
					want := slices.Clone(once)
					slices.SortFunc(want, func(a, b *block.BlockRef) int { return strings.Compare(a.MarshalString(), b.MarshalString()) })
					if !slices.EqualFunc(refs, want, (*block.BlockRef).EqualsRef) {
						t.Fatalf("page %d: list of %d verifies to %d refs, want %d", i, len(list), len(refs), len(want))
					}
				}
			}
		})
	}
}

// requireOpaque requires every reader built on the scan to refuse data: no
// hits, an opaque read, no proof of a list that names children, and no
// verified list.
func requireOpaque(t *testing.T, name string, data []byte, listed []*block.BlockRef, held func(*block.BlockRef) bool) {
	// The scan reads nothing from the bytes.
	t.Helper()
	ctx := t.Context()
	if hits, ok := Hits(data); ok || len(hits) != 0 {
		t.Fatalf("%s: scan read %d hits, ok=%v", name, len(hits), ok)
	}
	if missed, extra := Compare(listed, data); len(missed) != len(listed) || len(extra) != 0 {
		t.Fatalf("%s: compare missed %d of %d and found %d extra", name, len(missed), len(listed), len(extra))
	}

	// Under an authenticating transform they prove no list with children.
	sealed := scanSealed(t)
	stored, err := sealed.EncodeBlock(slices.Clone(data))
	if err != nil {
		t.Fatal(err)
	}
	hits, opaque, err := Read(sealed, slices.Clone(stored))
	if err != nil || !opaque || len(hits) != 0 {
		t.Fatalf("%s: read %d hits, opaque=%v: %v", name, len(hits), opaque, err)
	}
	if _, cause := Prove(sealed, hits, opaque, listed, true); cause != CauseOpaqueListed {
		t.Fatalf("%s: prove returned cause %q", name, cause)
	}
	if _, cause := Prove(sealed, hits, opaque, nil, false); cause != CauseOpaqueUnlisted {
		t.Fatalf("%s: prove without a list returned cause %q", name, cause)
	}

	// Verify refuses the list even when every block it names is held.
	all := func(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
		out := make([]bool, len(refs))
		for i, ref := range refs {
			out[i] = held(ref)
		}
		return out, nil
	}
	if refs, proved, err := Verify(ctx, sealed, stored, listed, true, all); err != nil || proved || refs != nil {
		t.Fatalf("%s: verified %d refs, proved=%v: %v", name, len(refs), proved, err)
	}
}

// TestPageTreePagesFailClosed checks that bytes that are not exactly one
// well-formed page of block-store hashes stay opaque: a damaged page, and a
// well-formed page that names a hash no block store holds.
func TestPageTreePagesFailClosed(t *testing.T) {
	// Build a leaf of every value kind and an internal page.
	ctx := t.Context()
	store := block_mock.NewMockStore(hash.HashType_HashType_BLAKE3)
	pages := buildScanPages(t, store, func(tx *kvtx_block_pagetree.Tx) {
		for i := range 3000 {
			value := scanTestValue([]int{0, 20, 900, 1000, 1500}[i%5], uint64(i))
			if err := tx.Set(ctx, []byte(fmt.Sprintf("key/%06d", i)), value); err != nil {
				t.Fatal(err)
			}
		}
	})
	held := func(*block.BlockRef) bool { return true }

	for i, sp := range pages {
		// Damage the page's framing in each way that keeps no page.
		if len(sp.refs) == 0 {
			t.Fatalf("page %d holds no ref", i)
		}
		count := binary.LittleEndian.Uint32(sp.data[len(sp.data)-4:])
		withCount := func(n uint32) []byte {
			return binary.LittleEndian.AppendUint32(slices.Clone(sp.data[:len(sp.data)-4]), n)
		}
		level := slices.Clone(sp.data)
		level[1] ^= 1
		format := slices.Clone(sp.data)
		format[0] = 2
		for name, data := range map[string][]byte{
			"cut short by a byte": sp.data[:len(sp.data)-1],
			"cut in half":         sp.data[:len(sp.data)/2],
			"header alone":        sp.data[:2],
			"one byte more":       append(slices.Clone(sp.data), 0),
			"two pages":           append(slices.Clone(sp.data), sp.data...),
			"no entry":            withCount(0),
			"one entry fewer":     withCount(count - 1),
			"one entry more":      withCount(count + 1),
			"count of all ones":   withCount(0xffffffff),
			"other level":         level,
			"other format":        format,
		} {
			requireOpaque(t, fmt.Sprintf("page %d, %s", i, name), data, sp.refs, held)
		}

		// Any single damaged byte leaves bytes that are opaque or that the
		// scan reads exactly as the typed decode does, and never panics.
		rng := rand.New(rand.NewPCG(uint64(i), 5))
		for range 400 {
			damaged := slices.Clone(sp.data)
			damaged[rng.IntN(len(damaged))] ^= byte(1 + rng.IntN(255))
			hits, ok := Hits(damaged)
			_, typed, err := kvtx_block_pagetree.PageRefs(damaged)
			if ok != (err == nil) && ok {
				t.Fatalf("page %d: scan read bytes the typed decode refuses: %v", i, err)
			}
			if !ok {
				continue
			}
			if missed, _ := Compare(typed, damaged); len(missed) != 0 || len(hits) > len(typed) {
				t.Fatalf("page %d: scan of damaged bytes missed %d typed refs", i, len(missed))
			}
		}
	}

	// A page that names a hash no block store holds is well formed to its
	// typed decode and opaque to the scan, whatever else it names.
	empty := sha256.Sum256(nil)
	for name, h := range map[string]*hash.Hash{
		"a SHA-1 hash":            hash.NewHash(hash.HashType_HashType_SHA1, bytes.Repeat([]byte{0x11}, 20)),
		"a short SHA-256 digest":  hash.NewHash(hash.HashType_HashType_SHA256, bytes.Repeat([]byte{0x22}, 31)),
		"a long BLAKE3 digest":    hash.NewHash(hash.HashType_HashType_BLAKE3, bytes.Repeat([]byte{0x33}, 33)),
		"an empty payload's hash": hash.NewHash(hash.HashType_HashType_SHA256, empty[:]),
		"an unknown hash type":    hash.NewHash(hash.HashType(99), bytes.Repeat([]byte{0x44}, 32)),
	} {
		foreign := block.NewBlockRef(h)
		foreignPages := buildScanPages(t, store, func(tx *kvtx_block_pagetree.Tx) {
			// Name the foreign hash beside a real value block.
			_, cursor := block.NewTransaction(store, nil, foreign, nil)
			if err := tx.SetCursorAtKey(ctx, []byte("foreign"), cursor, false); err != nil {
				t.Fatal(err)
			}
			if err := tx.Set(ctx, []byte("real"), scanTestValue(5000, 9)); err != nil {
				t.Fatal(err)
			}
		})
		leaf := foreignPages[0]
		if len(leaf.refs) != 2 || !slices.ContainsFunc(leaf.refs, foreign.EqualsRef) {
			t.Fatalf("%s: typed decode holds %d refs", name, len(leaf.refs))
		}
		requireOpaque(t, "a page naming "+name, leaf.data, leaf.refs, held)
	}
}
