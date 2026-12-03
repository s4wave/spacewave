package kvtx_prefixer

import (
	"context"

	"github.com/s4wave/spacewave/db/kvtx"
)

// Prefixer prefixes a kvtx store.
type Prefixer struct {
	kvtx.ForwardStore
	prefix []byte
}

// NewPrefixer constructs a new object store prefixer.
func NewPrefixer(base kvtx.Store, prefix []byte) kvtx.Store {
	return &Prefixer{ForwardStore: kvtx.ForwardStore{Store: base}, prefix: prefix}
}

// NewTransaction returns a new transaction against the store.
// Indicate write if the transaction will not be read-only.
// The caller must call Discard() after finishing with the transaction.
func (p *Prefixer) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	// Open the base transaction before applying the key prefix.
	btx, err := p.Store.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}

	// Preserve write batching when wrapping a writable base transaction.
	tx := newTx(btx, p.prefix)
	if batch, ok := btx.(kvtx.WriteBatchTxOps); write && ok {
		return &writeBatchTx{tx: tx, batch: batch}, nil
	}

	return tx, nil
}

// _ is a type assertion
var _ kvtx.Store = (*Prefixer)(nil)
