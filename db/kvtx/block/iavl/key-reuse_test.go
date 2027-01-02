package kvtx_block_iavl

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
)

// TestSetCopiesKey checks that a caller may reuse its key buffer after Set. The
// tree's nodes keep the key until the commit writes them.
func TestSetCopiesKey(t *testing.T) {
	// Set keys from one buffer.
	ctx := t.Context()
	_, oc := buildTestEnv(t)
	tree := NewAVLTree(oc)
	tx, err := tree.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	var want []string
	var buf []byte
	for i := range 20 {
		buf = strconv.AppendInt(buf[:0], int64(100+i), 10)
		want = append(want, string(buf))
		if err := tx.Set(ctx, buf, []byte("value")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// The stored tree holds each key as it was set.
	rtx, err := tree.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	var got []string
	err = rtx.ScanPrefixKeys(ctx, nil, func(key []byte) error {
		got = append(got, string(key))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("tree holds %q, want %q", got, want)
	}
}

// TestCommitAfterDiscard checks that a commit of a discarded transaction fails,
// so its caller does not take the dropped writes as stored.
func TestCommitAfterDiscard(t *testing.T) {
	// Discard a transaction that holds a write.
	ctx := t.Context()
	_, oc := buildTestEnv(t)
	tx, err := NewAVLTree(oc).NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, []byte("lost"), []byte("x")); err != nil {
		t.Fatal(err)
	}
	tx.Discard()

	// Its commit reports that the write was dropped.
	if err := tx.Commit(ctx); !errors.Is(err, kvtx.ErrDiscarded) {
		t.Fatalf("Commit after Discard = %v", err)
	}
}
