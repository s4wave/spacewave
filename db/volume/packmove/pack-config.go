package packmove

import (
	"fmt"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile/writer"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
)

// DefaultPackBytes is the block data one pack holds when PackConfig.PackBytes
// is unset: half the packfile limit, so a pack's encoding of the blocks and
// their references stays well inside it.
const DefaultPackBytes = int(writer.DefaultMaxPackBytes / 2)

// PackConfig configures Pack.
type PackConfig struct {
	// Source is the volume store whose blocks are packed. Pack only reads it,
	// and may share the file with the process that writes it.
	Source kvtx.Store
	// Keys holds the key layout of Source.
	Keys *store_kvkey.KVKey
	// WorldStoreID is the bucket ID of the World's block store. Pack leaves
	// alone the blocks the reference graph reaches from any other root.
	WorldStoreID string
	// SQL is the World's rows in a SQL block store, which PackSQL packs.
	// Pack ignores it.
	SQL SQLRows
	// ListPath is the key list PackList packs, as FindUnpacked writes it.
	// Pack and PackSQL ignore it.
	ListPath string
	// Packer receives the packs.
	Packer BlockPacker
	// KeyStart is the key a run starts after: a block key relative to the
	// block prefix for Pack, a row key for PackSQL. Nil starts at the first
	// key.
	KeyStart []byte
	// KeyEnd is the key a run stops before, in the same space as KeyStart.
	// Nil runs to the last key. Runs over disjoint ranges, each with its own
	// log, pack in parallel.
	KeyEnd []byte
	// LogPath is the pack log, created when missing. A log from an earlier
	// run resumes that run.
	LogPath string
	// PackBytes is the block data one pack holds. Zero uses
	// DefaultPackBytes.
	PackBytes int
	// BytesPerSecond limits the block data uploaded per second. Zero or
	// less does not limit uploads.
	BytesPerSecond int64
	// Uploads is the number of packs uploading at once. Zero or less
	// uploads one at a time.
	Uploads int
	// SkipRest leaves out the measure of the keys outside the block range.
	SkipRest bool
	// Progress receives the totals after each committed pack and each
	// measured chunk. A nil callback reports nothing. Calls do not overlap.
	Progress func(PackProgress)
}

// ShardLogPaths returns the logs of a run split into n key-range shards: the
// first shard logs to path and shard i to path with .NN appended.
func ShardLogPaths(path string, n int) []string {
	paths := []string{path}
	for i := 1; i < n; i++ {
		paths = append(paths, fmt.Sprintf("%s.%02d", path, i))
	}
	return paths
}
