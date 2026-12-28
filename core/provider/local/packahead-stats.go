package provider_local

import (
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/packfile/packahead"
)

// PackaheadStats is a block store's packahead log: whether it diverts new
// values, its drain's finalized packs and counts, and its write counts. The
// counts restart with each mount.
type PackaheadStats struct {
	// Divert is set while the store diverts new values to the log.
	Divert bool
	// DrainStatus counts the log's finalized packs and the drain's uploads.
	packahead.DrainStatus
	// PackedStats counts the writes the log took.
	block_store_writeback.PackedStats
}
