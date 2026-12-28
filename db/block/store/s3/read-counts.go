package block_store_s3

// ReadCounts counts a PackStore's block reads by where their bytes came from.
// Concurrent reads of one block that share a read count once.
type ReadCounts struct {
	// Cached counts the blocks the read cache served, which held their hash.
	Cached uint64
	// CacheRejected counts the read cache's answers whose bytes failed the
	// block's hash, so the bucket served each of them instead.
	CacheRejected uint64
	// Bucket counts the blocks read from the bucket with one range read.
	Bucket uint64
	// Packs counts the blocks read through the pack readers, from the bucket
	// or the readers' own memory.
	Packs uint64
	// BatchBlocks counts the blocks ReadBatch read from the bucket.
	BatchBlocks uint64
	// BatchReads counts the range reads ReadBatch made for them, so
	// BatchBlocks/BatchReads is the blocks one read carried.
	BatchReads uint64
	// BatchBytes counts the bytes those reads carried, wanted or not.
	BatchBytes uint64
	// Spanned counts the blocks cut from the spans a subtree walk read to
	// its blocks' reaches, read again without a request.
	Spanned uint64

	// WindowBytes counts the bytes the pack readers' range windows of block
	// payloads downloaded from the bucket.
	WindowBytes uint64
	// TailBytes counts the bytes the pack readers downloaded for index tails.
	TailBytes uint64
	// ExtentBytes counts the bytes the one range read of a block's extent
	// downloaded.
	ExtentBytes uint64
	// IndexBytes counts the bytes of the tails and entry objects that the
	// indexer and adoption downloaded.
	IndexBytes uint64
	// WholeBytes counts the bytes of packs read whole, as a compaction does.
	WholeBytes uint64
	// OtherBytes counts the bytes of the remaining reads, such as the
	// reclaim state.
	OtherBytes uint64
	// WindowFetches counts the range reads behind WindowBytes.
	WindowFetches uint64
	// TailFetches counts the range reads behind TailBytes.
	TailFetches uint64
	// WindowLatency times the range reads behind WindowBytes, failed ones
	// included.
	WindowLatency RangeLatency
	// TailLatency times the range reads behind TailBytes, failed ones
	// included.
	TailLatency RangeLatency
	// ExtentLatency times the range reads behind ExtentBytes, failed ones
	// included.
	ExtentLatency RangeLatency
}

// readMode records what a bucket download was for, in ReadCounts' byte counts.
type readMode int

const (
	readBatch readMode = iota
	readWindow
	readTail
	readExtent
	readIndex
	readWhole
	readOther
	readModes
)
