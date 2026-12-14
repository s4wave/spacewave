package provider_local

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/sirupsen/logrus"
)

// p2pSourceStatus is the readiness of the account's P2P source, as a placed
// store's read resolves it.
type p2pSourceStatus uint8

const (
	// p2pSourceStarting is a P2P sync generation still in its startup pass,
	// or an account whose auto-start has not decided whether it needs P2P
	// sync. A peer may hold the block, so a read every other source missed
	// is unavailable.
	p2pSourceStarting p2pSourceStatus = iota
	// p2pSourceRunning is a generation that finished its startup pass. Its
	// DEX store answers for the buckets it serves, and a bucket it serves no
	// store for has no peer to ask.
	p2pSourceRunning
	// p2pSourceNotNeeded is an account whose auto-start found no paired
	// Device, other Session or shared Space, so no peer holds its blocks and a
	// read every other source missed is not found.
	p2pSourceNotNeeded
)

// peerSource returns the store's peer reads, which count their outcomes in
// counts.
func (t *bstoreTracker) peerSource(le *logrus.Entry, counts *peerReadCounts) block_store.StoreSource {
	// A store with no peers to ask reads none.
	if conf := t.nodePushConfig(); conf != nil && conf.NoPeers {
		return func() block.StoreOps { return nil }
	}

	// Read the bucket's P2P store, counting each read's outcome.
	bucketID := t.bucketID()
	return newPeerMissSource(
		le,
		func() block.StoreOps { return t.a.getP2PStore(bucketID) },
		func(ctx context.Context) block.StoreOps { return t.a.waitP2PStore(ctx, bucketID) },
		t.a.p2pSourceStatus,
		counts,
	)
}
