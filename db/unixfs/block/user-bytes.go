package unixfs_block

import "github.com/s4wave/spacewave/db/block"

// GetUserBytes returns the values of the node's extended attributes. The node's
// inline file content is a sub-block that returns its own.
func (n *FSNode) GetUserBytes() [][]byte {
	var out [][]byte
	for _, attr := range n.GetXattrs() {
		if len(attr.GetValue()) != 0 {
			out = append(out, attr.GetValue())
		}
	}
	return out
}

// _ checks a scan leaves out a node's extended attributes.
var _ block.BlockWithUserBytes = (*FSNode)(nil)
