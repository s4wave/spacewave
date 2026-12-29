package provider_local

import (
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/sirupsen/logrus"
)

// peerSource returns the store's peer reads, which count their outcomes in
// counts.
func (t *bstoreTracker) peerSource(le *logrus.Entry, counts *peerReadCounts) block_store.StoreSource {
	// Read the bucket's P2P store, counting each read's outcome.
	bucketID := t.bucketID()
	return newPeerMissSource(le, bucketID, t.a.peerSync, counts)
}
