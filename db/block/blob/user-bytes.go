package blob

import "github.com/s4wave/spacewave/db/block"

// GetUserBytes returns the content of an inline blob.
func (b *Blob) GetUserBytes() [][]byte {
	if len(b.GetRawData()) == 0 {
		return nil
	}
	return [][]byte{b.GetRawData()}
}

// _ checks a scan leaves out a blob's content.
var _ block.BlockWithUserBytes = (*Blob)(nil)
