package provider_local

import "strings"

// ProviderID is the default ID for the local provider.
const ProviderID = "local"

// StorageVolumeID returns the storage volume id for a provider account.
func StorageVolumeID(providerID, accountID string) string {
	return strings.Join([]string{
		"p",
		providerID,
		accountID,
	}, "/")
}

// BlockStoreBucketID returns the bucket id for a block store.
func BlockStoreBucketID(providerID, accountID, blockStoreID string) string {
	return strings.Join([]string{
		"p",
		providerID,
		accountID,
		"blk",
		blockStoreID,
	}, "/")
}

// BlockStoreWritebackObjectStoreID returns the object store id holding a block
// store's queued uploads.
func BlockStoreWritebackObjectStoreID(providerID, accountID, blockStoreID string) string {
	return BlockStoreBucketID(providerID, accountID, blockStoreID) + "/writeback"
}

// BlockStoreFileSegmentsObjectStoreID returns the object store id holding a
// block store's SegmentIndex: the linked file ranges its blocks can be read
// from on this Device.
func BlockStoreFileSegmentsObjectStoreID(providerID, accountID, blockStoreID string) string {
	return BlockStoreBucketID(providerID, accountID, blockStoreID) + "/filesegments"
}

// BlockStoreLocalID returns the local block store id for a block store.
func BlockStoreLocalID(providerID, accountID, blockStoreID string) string {
	// use the same id format as the bucket id
	return BlockStoreBucketID(providerID, accountID, blockStoreID)
}

// SobjectObjectStoreID returns the object store id for shared objects.
func SobjectObjectStoreID(providerID, accountID string) string {
	return strings.Join([]string{
		"p",
		providerID,
		accountID,
		"so",
	}, "/")
}

// SobjectBlockStoreID returns the block store id for a shared object.
// Block stores backing a shared object share the shared object's ULID
// verbatim. No prefix is added.
func SobjectBlockStoreID(sobjectID string) string {
	return sobjectID
}

// SharedObjectBlockStoreID returns the block store ID for a shared object.
func (a *ProviderAccount) SharedObjectBlockStoreID(sobjectID string) string {
	return SobjectBlockStoreID(sobjectID)
}

// TransferCheckpointObjectStoreID returns the object store ID for transfer
// checkpoints on this local account.
func (a *ProviderAccount) TransferCheckpointObjectStoreID() string {
	return SobjectObjectStoreID(a.GetProviderID(), a.GetAccountID())
}

// SobjectObjectStorePrefix returns the object store prefix under which every
// key of the shared object with the given id lives. Ids are DNS labels, so the
// prefix holds no other object's keys.
func SobjectObjectStorePrefix(sharedObjectID string) []byte {
	return []byte("so/" + sharedObjectID + "/")
}

// SobjectObjectStoreHostStateKey returns the object store key for a shared object with the given id.
func SobjectObjectStoreHostStateKey(sharedObjectID string) []byte {
	return []byte(strings.Join([]string{
		"so",
		sharedObjectID,
		"host",
	}, "/"))
}

// SobjectOriginKey returns the object store key of the origin a shared object
// was created with, such as the transfer run that added it. Its value is
// opaque to the account. It lives under the object's prefix, so deleting the
// object deletes it.
func SobjectOriginKey(sharedObjectID string) []byte {
	return []byte(strings.Join([]string{
		"so",
		sharedObjectID,
		"origin",
	}, "/"))
}

// SobjectObjectStoreJoinRequestsKey returns the object store key for the
// pending join requests of a shared object.
func SobjectObjectStoreJoinRequestsKey(sharedObjectID string) []byte {
	return []byte(strings.Join([]string{
		"so",
		sharedObjectID,
		ProviderID,
		"join-requests",
	}, "/"))
}

// SessionObjectStoreID returns the object store id for sessions.
func SessionObjectStoreID(providerID, accountID string) string {
	return strings.Join([]string{
		"p",
		providerID,
		accountID,
		"sess",
	}, "/")
}

// SessionObjectStorePrivKey returns the object store key for the priv key for a session with the given id.
func SessionObjectStorePrivKey(sessionID string) []byte {
	return []byte(strings.Join([]string{
		sessionID,
		"pk",
	}, "/"))
}

// SessionObjectStoreStateKey returns the object store key for the state for a session with the given id.
func SessionObjectStoreStateKey(sessionID string) []byte {
	return []byte(strings.Join([]string{
		sessionID,
		"state",
	}, "/"))
}

// SobjectObjectStoreListKey returns the object store key for the shared object list.
func SobjectObjectStoreListKey() []byte {
	return []byte("so-list")
}

// SobjectReleaseMarkPrefix returns the object store prefix of the release
// marks. A delete writes its mark in the transaction that unlists the object
// and removes it once the object's block roots are released, so a mark records
// a delete whose release has not finished. It is outside every so/<id>/
// prefix, so the delete of an object's state keeps it.
func SobjectReleaseMarkPrefix() []byte {
	return []byte("so-release/")
}

// SobjectReleaseMarkKey returns the object store key of the release mark of
// the shared object with the given id. Its value is the block store id whose
// bucket the release frees.
func SobjectReleaseMarkKey(sharedObjectID string) []byte {
	return append(SobjectReleaseMarkPrefix(), sharedObjectID...)
}

// SobjectBindingKey returns the object store key for a shared object binding purpose.
func SobjectBindingKey(purpose string) []byte {
	return []byte(strings.Join([]string{
		"so-binding",
		purpose,
	}, "/"))
}
