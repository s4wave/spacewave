package kvtx

import (
	"bytes"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
)

// TestFreePageReclaim checks that the reclaim refuses a store that cannot
// return pages, that on a SQLite Volume it returns every page deletes freed
// and stops by itself with the kept values intact, and that a closed Volume
// refuses it.
func TestFreePageReclaim(t *testing.T) {
	// An in-memory store has no file to return pages from.
	mem, _ := openConfVolume(t, newGuardedStore(t), &store_kvtx.Config{})
	if err := mem.SetFreePageReclaim(true); err == nil {
		t.Fatal("reclaim started on a store without free pages")
	}

	// Free pages in a SQLite file under a Volume: write values and delete
	// all but every eighth.
	ctx := t.Context()
	store, err := store_kvtx_sqlite.Open(ctx, filepath.Join(t.TempDir(), "volume.db"), "kv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	v, _ := openConfVolume(t, store, &store_kvtx.Config{})
	value := bytes.Repeat([]byte{3}, 16<<10)
	key := func(i int) []byte { return []byte("reclaim-test/" + strconv.Itoa(i)) }
	for _, del := range []bool{false, true} {
		tx, err := store.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 256 {
			switch {
			case !del:
				err = tx.Set(ctx, key(i), value)
			case i%8 != 0:
				err = tx.Delete(ctx, key(i))
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if st := v.FreePageReclaimStatus(); st.Running || st.Reclaimed != 0 || st.Free != -1 || st.Slices != 0 {
		t.Fatalf("status before start %+v", st)
	}

	// Refuse an invalid pace, and set one of small slices back to back,
	// yielding to queued writers.
	if err := v.SetFreePageReclaimPace(kvtx.FreePageReclaimPace{Hold: time.Millisecond, MaxPages: 31}); err == nil {
		t.Fatal("pace with 31 pages a slice accepted")
	}
	if err := v.SetFreePageReclaimPace(kvtx.FreePageReclaimPace{Hold: time.Second, MaxPages: 48, YieldToWriters: true, Vacuum: true}); err != nil {
		t.Fatal(err)
	}

	// Turn it off at once and on again, and wait for it to stop by itself.
	if err := v.SetFreePageReclaim(true); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFreePageReclaim(false); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFreePageReclaim(true); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := v.FreePageReclaimStatus()
		if !st.Running {
			if st.Reclaimed < 800 || st.Free != 0 {
				t.Fatalf("stopped with %d pages returned, %d free", st.Reclaimed, st.Free)
			}
			// Slices held at most 48 pages, so the job took at least
			// Reclaimed/48 slices and one that found none.
			if st.LastPages > 48 || st.Slices < st.Reclaimed/48+1 || st.Hold <= 0 || st.LastHold > st.Hold {
				t.Fatalf("slice stats %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reclaim still running after 20 s")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The kept values read back.
	rtx, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	for i := 0; i < 256; i += 8 {
		got, ok, err := rtx.Get(ctx, key(i))
		if err != nil || !ok || !bytes.Equal(got, value) {
			t.Fatalf("kept %d: found %v, err %v", i, ok, err)
		}
	}

	// A closed Volume refuses it.
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFreePageReclaim(true); err == nil {
		t.Fatal("reclaim started on a closed Volume")
	}
}
