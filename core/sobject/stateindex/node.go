package sobject_stateindex

import (
	"bytes"
	"crypto/sha256"

	"github.com/pkg/errors"
)

// Validate checks the descriptor's shape: every hash it names has the hash
// size, and only the checkpoint record may be absent.
func (d *Descriptor) Validate() error {
	if len(d.GetConfigRecord()) != sha256.Size {
		return errors.Wrap(ErrMalformed, "descriptor config record")
	}
	if n := len(d.GetCheckpointRecord()); n != 0 && n != sha256.Size {
		return errors.Wrap(ErrMalformed, "descriptor checkpoint record")
	}
	for _, list := range lists {
		if len(list.root(d)) != sha256.Size {
			return errors.Wrapf(ErrMalformed, "descriptor root of list %d", list)
		}
	}
	return nil
}

// Validate checks the node's shape on its own: its level and entry count are
// within bounds and its keys strictly increase. Only a leaf may be empty, as
// the root of an empty list. Where the node sits in its tree is checked when
// the tree is read.
func (n *Node) Validate() error {
	// Bound the level and the entries.
	entries := n.GetEntries()
	if n.GetLevel() > MaxLevel || len(entries) > MaxNodeEntries || len(entries) == 0 && n.GetLevel() != 0 {
		return errors.Wrap(ErrMalformed, "node level or entry count")
	}

	// Require bounded keys in strictly increasing order and full hashes.
	for i, entry := range entries {
		key := entry.GetKey()
		if len(key) == 0 || len(key) > MaxKeySize || len(entry.GetHash()) != sha256.Size {
			return errors.Wrapf(ErrMalformed, "node entry %d", i)
		}
		if i > 0 && bytes.Compare(entries[i-1].GetKey(), key) >= 0 {
			return errors.Wrapf(ErrMalformed, "node entry %d out of order", i)
		}
	}
	return nil
}
