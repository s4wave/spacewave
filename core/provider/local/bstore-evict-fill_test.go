package provider_local

import (
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/db/block"
	block_store_fillcache "github.com/s4wave/spacewave/db/block/store/fillcache"
	block_store_memcache "github.com/s4wave/spacewave/db/block/store/memcache"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/packahead"
	"github.com/sirupsen/logrus"
)

// TestEvictHandoffFollowsSwitch walks the drain's hand-off through the
// switch and the account's fill cache: off, or with a memory cache, the
// drain hands off nothing; on with the disk cache, it hands evicted values
// to that cache, which serves them.
func TestEvictHandoffFollowsSwitch(t *testing.T) {
	// Build a tracker for one account and clear the globals afterwards.
	ctx := t.Context()
	tracker := &bstoreTracker{a: &ProviderAccount{t: &providerAccountTracker{
		accountInfo: &provider.ProviderAccountInfo{ProviderId: "local", ProviderAccountId: "evict-fill"},
	}}}
	t.Cleanup(func() {
		SetPackaheadEvictFill(false)
		SetFillCache("local", "evict-fill", nil)
	})

	// A memory cache takes no evicted values, even with the switch on.
	SetFillCache("local", "evict-fill", block_store_memcache.New(0))
	SetPackaheadEvictFill(true)
	if tracker.evictHandoff() != nil {
		t.Fatal("the memory fill cache was given evicted values")
	}

	// The disk cache takes them only while the switch is on.
	disk, err := block_store_fillcache.Open(ctx, logrus.NewEntry(logrus.New()), filepath.Join(t.TempDir(), "cache"), block_store_fillcache.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(disk.Close)
	SetFillCache("local", "evict-fill", disk)
	SetPackaheadEvictFill(false)
	if tracker.evictHandoff() != nil {
		t.Fatal("the switch is off but the drain hands off")
	}
	SetPackaheadEvictFill(true)
	handoff := tracker.evictHandoff()
	if handoff == nil {
		t.Fatal("the switch is on but the drain hands off nothing")
	}

	// Hand off one value as a packahead pack holds it: the cache serves it.
	data := []byte("evicted packahead value")
	ref, _ := block.BuildBlockRef(data, nil)
	value, err := block.EncodeBlockObject(data, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	err = handoff(ctx, []packahead.EvictedValue{{Block: packahead.Block{Key: packfile.BlockKey(ref.GetHash()), Value: value}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := disk.View().GetStoredBlock(ctx, ref)
	if err != nil || got == nil || string(got.Data) != string(data) {
		t.Fatalf("the fill cache served %v, %v after the hand-off", got, err)
	}
}
