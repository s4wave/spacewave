package bstore_world

import (
	"strings"
)

const (
	// BlockStoreStatePrefix is the prefix applied to local bstore IDs.
	BlockStoreStatePrefix = "bstore/"

	// BlockStoreStateTypeID is the type identifier for a BlockStoreState.
	//
	// The object contents is a BlockStoreStateInfo message.
	BlockStoreStateTypeID = "bstore/state"
)

// NewBlockStoreStateKey builds a key from a local bstore id.
func NewBlockStoreStateKey(providerID, providerAccID, bstoreID string) string {
	return strings.Join([]string{
		BlockStoreStatePrefix,
		providerID,
		"/",
		providerAccID,
		"/",
		bstoreID,
	}, "")
}
