package kvtx_prefixer

import (
	"context"

	"github.com/s4wave/spacewave/db/kvtx"
)

// writeBatchTx forwards write batches to the underlying transaction, prefixing
// each key. It exists only when the wrapped transaction supports batches.
type writeBatchTx struct {
	*tx
	// batch is the underlying transaction's write-batch capability.
	batch kvtx.WriteBatchTxOps
}

// ApplyWriteBatch prefixes each key and forwards the batch to the underlying
// transaction. It rejects empty keys before mutating anything.
func (t *writeBatchTx) ApplyWriteBatch(ctx context.Context, entries []kvtx.WriteBatchEntry) error {
	// Reject empty keys and size the array the prefixed keys share.
	size := len(entries) * len(t.prefix)
	for i := range entries {
		if len(entries[i].Key) == 0 {
			return kvtx.ErrEmptyKey
		}
		size += len(entries[i].Key)
	}

	// Forward a copy of the batch that has the prefixed keys.
	buf := make([]byte, 0, size)
	prefixed := make([]kvtx.WriteBatchEntry, len(entries))
	for i, entry := range entries {
		prefixed[i] = entry
		buf, prefixed[i].Key = t.appendKey(buf, entry.Key)
	}
	return t.batch.ApplyWriteBatch(ctx, prefixed)
}
