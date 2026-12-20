package block_gc

import (
	"bytes"
	"sort"
)

// usageStoredOrder sorts a graph's stored keys with their sizes.
type usageStoredOrder struct {
	// g is the graph whose fixed and size it sorts.
	g *usageGraph
}

// Len returns the number of stored keys.
func (o usageStoredOrder) Len() int {
	return len(o.g.fixed)
}

// Less orders the keys bytewise.
func (o usageStoredOrder) Less(i, j int) bool {
	return bytes.Compare(o.g.fixed[i][:], o.g.fixed[j][:]) < 0
}

// Swap swaps two keys with their sizes.
func (o usageStoredOrder) Swap(i, j int) {
	o.g.fixed[i], o.g.fixed[j] = o.g.fixed[j], o.g.fixed[i]
	o.g.size[i], o.g.size[j] = o.g.size[j], o.g.size[i]
}

// _ is a type assertion.
var _ sort.Interface = usageStoredOrder{}
