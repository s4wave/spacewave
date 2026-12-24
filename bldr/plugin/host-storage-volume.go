package bldr_plugin

import (
	"encoding/base64"

	"github.com/pkg/errors"
)

// HostStorageVolumeIDPrefix starts every ID that HostStorageVolumeID returns.
const HostStorageVolumeIDPrefix = "sv-"

// ResolveHostStorageID returns the host storage that storageID selects. Empty selects
// the default storage.
func ResolveHostStorageID(storageID string) string {
	if storageID == "" {
		return "default"
	}
	return storageID
}

// HostStorageVolumeID returns the ID under which the host bus serves the volume
// storageVolumeID of the storage storageID while a plugin has it open.
func HostStorageVolumeID(storageID, storageVolumeID string) string {
	return HostStorageVolumeIDPrefix +
		base64.RawURLEncoding.EncodeToString([]byte(ResolveHostStorageID(storageID))) + "/" +
		base64.RawURLEncoding.EncodeToString([]byte(storageVolumeID))
}

// Validate checks that the request names a volume.
func (r *DeleteStorageVolumeRequest) Validate() error {
	if r.GetStorageVolumeId() == "" {
		return errors.New("storage_volume_id: cannot be empty")
	}
	return nil
}
