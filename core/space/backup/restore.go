package space_backup

import (
	"cmp"
	"context"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	auth_password "github.com/s4wave/spacewave/auth/method/password"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/sirupsen/logrus"
)

// IndexDir is the folder below a backup's prefix that holds its indexes.
const IndexDir = "snapshots/"

// maxIndexBytes bounds the index object a restore reads.
const maxIndexBytes = 16 << 20

// SpacePrefix returns the key prefix, below a backend's root, of a Space's
// backup.
func SpacePrefix(spaceID string) string {
	return "space-backups/" + spaceID + "/"
}

// parseIndexName reports whether name, the part of an index key after
// IndexDir, has the <seqno>-<ulid> form IndexKey writes.
func parseIndexName(name string) bool {
	// Check the zero padded seqno.
	seqno, id, ok := strings.Cut(name, "-")
	if !ok || len(seqno) != 20 {
		return false
	}
	if _, err := strconv.ParseUint(seqno, 10, 64); err != nil {
		return false
	}

	// Check the ULID.
	_, err := ulid.ParseULID(id)
	return err == nil
}

// IndexKeyOf returns the key below prefix of the index name names: its
// <seqno>-<ulid> name, with or without the snapshots/ folder.
func IndexKeyOf(prefix, name string) (string, error) {
	name = strings.TrimPrefix(name, IndexDir)
	if !parseIndexName(name) {
		return "", errors.Errorf("snapshot %q is not a %s<seqno>-<ulid> name", name, IndexDir)
	}
	return prefix + IndexDir + name, nil
}

// ListIndexKeys lists all backup snapshot names under prefix in newest-first
// order (highest seqno, then newest ULID). Each returned name has the
// <seqno>-<ulid> form without the prefix or snapshots/ directory.
func ListIndexKeys(ctx context.Context, objects block_store_s3.ObjectStore, bucket, prefix string) ([]string, error) {
	// Collect every object under snapshots/ that matches the index name format.
	dir := prefix + IndexDir
	var names []string
	err := objects.ListObjects(ctx, bucket, dir, func(key string, _ int64) error {
		name := strings.TrimPrefix(key, dir)
		if parseIndexName(name) {
			names = append(names, name)
		}
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "list backup snapshots")
	}

	// Sort newest-first so callers can present the latest snapshot at the top.
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Compare(b, a)
	})
	return names, nil
}

// NewestIndexKey lists the indexes of the backup at prefix and returns the
// key of the newest: the highest seqno, then the newest ULID. Keys sort in
// that order because IndexKey pads the seqno.
func NewestIndexKey(ctx context.Context, objects block_store_s3.ObjectStore, bucket, prefix string) (string, error) {
	// Keep the greatest key of the index form.
	dir := prefix + IndexDir
	var newest string
	err := objects.ListObjects(ctx, bucket, dir, func(key string, _ int64) error {
		if parseIndexName(strings.TrimPrefix(key, dir)) && key > newest {
			newest = key
		}
		return nil
	})
	if err != nil {
		return "", errors.Wrap(err, "list backup snapshots")
	}

	// Refuse a location that holds no index.
	if newest == "" {
		return "", errors.Errorf("no backup snapshot found under %s", dir)
	}
	return newest, nil
}

// ReadIndex reads and decodes the index object at key.
func ReadIndex(ctx context.Context, objects block_store_s3.ObjectStore, bucket, key string) (*Index, error) {
	// Read the object, bounded in size.
	body, err := objects.GetObject(ctx, bucket, key)
	if err != nil {
		return nil, errors.Wrapf(err, "read backup snapshot %s", key)
	}
	data, err := io.ReadAll(io.LimitReader(body, maxIndexBytes+1))
	_ = body.Close()
	if err != nil {
		return nil, errors.Wrapf(err, "read backup snapshot %s", key)
	}
	if len(data) > maxIndexBytes {
		return nil, errors.Errorf("backup snapshot %s is larger than %d bytes", key, maxIndexBytes)
	}

	// Decode the index.
	index := &Index{}
	if err := index.UnmarshalVT(data); err != nil {
		return nil, errors.Wrapf(err, "decode backup snapshot %s", key)
	}
	return index, nil
}

// UnsealWithPassword unseals an index with the account password. A local
// account derives its entity key with the account id as the username and a
// cloud account with the entity id, so it tries each name the index header
// carries, deriving the next key only when the last did not unlock it.
func UnsealWithPassword(index *Index, password []byte) (*Snapshot, error) {
	// Collect the distinct usernames the header names.
	if len(password) == 0 {
		return nil, errors.New("account password is required")
	}
	var names []string
	for _, name := range []string{index.GetProviderAccountId(), index.GetEntityId()} {
		if name != "" && (len(names) == 0 || names[0] != name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, errors.New("backup snapshot names no account to derive a password key for")
	}

	// Try the keys of each username in turn.
	for _, name := range names {
		var keys []crypto.PrivKey
		for key, err := range auth_password.KeysWithUsernamePassword(name, password) {
			if err != nil {
				return nil, errors.Wrap(err, "derive entity key")
			}
			keys = append(keys, key)
		}
		snapshot, err := Unseal(index, keys)
		if err == nil {
			return snapshot, nil
		}
	}
	return nil, errors.New("the password does not unlock this backup snapshot")
}

// UnsealWithPem unseals an index with a PEM entity private key, such as the
// backup key auth backup generate writes.
func UnsealWithPem(index *Index, pem []byte) (*Snapshot, error) {
	// Parse the key.
	key, err := keypem.ParsePrivKeyPem(pem)
	if err != nil {
		return nil, errors.Wrap(err, "parse PEM entity key")
	}
	if key == nil {
		return nil, errors.New("the PEM file holds no private key")
	}

	// Unlock the envelope with it.
	snapshot, err := Unseal(index, []crypto.PrivKey{key})
	if err != nil {
		return nil, errors.Wrap(err, "the PEM key does not unlock this backup snapshot")
	}
	return snapshot, nil
}

// OpenReadOnly opens the packs of the backup at prefix for reading. It keeps
// its pack index in memory and writes none, so a restore needs no local
// state, and it never deletes or writes a remote object.
func OpenReadOnly(le *logrus.Entry, objects block_store_s3.ObjectStore, bucket, prefix string) *block_store_s3.PackStore {
	return block_store_s3.NewPackStore(le, objects, bucket, prefix, &block_store_s3.PackStoreOptions{
		KeepPacks:     true,
		SoleWriter:    true,
		Index:         kvtx_inmem.NewStore(),
		ReadOnlyIndex: true,
	})
}
