package provider_local

import (
	"sync/atomic"

	"github.com/pkg/errors"
)

// ErrRemoteStorageRefused is the error of every storage backend client the
// account would build while remote storage is refused.
var ErrRemoteStorageRefused = errors.New("remote storage refused")

// remoteStorageRefused is the refusal SetRemoteStorageRefused sets.
var remoteStorageRefused atomic.Bool

// SetRemoteStorageRefused makes the account build no client of any storage
// backend: no S3 bucket, FTPS or SFTP directory, SQL database or Google Drive
// folder, whatever the account settings record. Each client builder fails with
// ErrRemoteStorageRefused before it reads a credential's server or opens a
// connection, so a copy of an account's data runs on its local blocks alone.
// Set it before the account starts.
//
// A refusal keeps every record of the remote store: a placed store keeps its
// placement and queues its writes for upload, its upload routine waits
// instead of retrying, its reads skip the backend and its read fallback, and
// it evicts nothing, since nothing could read an evicted block back. A
// pending storage release keeps the store's objects and stays pending. Off,
// the default, every builder runs as it would without the switch.
func SetRemoteStorageRefused(on bool) {
	remoteStorageRefused.Store(on)
}

// refuseRemote returns ErrRemoteStorageRefused naming the backend kind and
// where it lives while remote storage is refused, else nil.
func refuseRemote(kind, where string) error {
	if !remoteStorageRefused.Load() {
		return nil
	}
	return errors.Wrapf(ErrRemoteStorageRefused, "%s %s", kind, where)
}
