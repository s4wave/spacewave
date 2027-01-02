package block

// BlockWithUserBytes is a block or sub-block that holds bytes a user wrote, such
// as a small file's content. What they look like says nothing of the block, so a
// scan of the block for refs leaves them out.
type BlockWithUserBytes interface {
	// GetUserBytes returns the fields a user wrote, as they are encoded.
	GetUserBytes() [][]byte
}

// UserBytes returns the user's bytes in blk and its sub-blocks at any depth.
func UserBytes(blk any) [][]byte {
	// Take the block's own.
	var out [][]byte
	if holder, ok := blk.(BlockWithUserBytes); ok {
		out = holder.GetUserBytes()
	}

	// Add those of its sub-blocks.
	if holder, ok := blk.(BlockWithSubBlocks); ok {
		for _, sub := range holder.GetSubBlocks() {
			if sub != nil && !sub.IsNil() {
				out = append(out, UserBytes(sub)...)
			}
		}
	}
	return out
}
