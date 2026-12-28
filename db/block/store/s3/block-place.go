//go:build !tinygo

package block_store_s3

// BlockPlace is where a store keeps a block. The zero place is unknown.
type BlockPlace struct {
	// Pack is the id of the pack.
	Pack string
	// Off is the offset of the block's bytes in the pack.
	Off int64
}
