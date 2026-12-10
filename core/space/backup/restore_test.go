package space_backup_test

import (
	"crypto/rand"
	"strings"
	"testing"

	space_backup "github.com/s4wave/spacewave/core/space/backup"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
)

// TestNewestIndexKey checks that the newest index is the highest seqno,
// whatever the listing order, and that other objects are ignored.
func TestNewestIndexKey(t *testing.T) {
	// Write indexes of seqnos 9 and 10 and objects of no index form.
	ctx := t.Context()
	srv := gdrivetest.New(t)
	client := newDriveClient(t, srv, nil)
	keys := []string{
		space_backup.IndexKey(backupPrefix, 10),
		space_backup.IndexKey(backupPrefix, 9),
		backupPrefix + space_backup.IndexDir + "notes",
		backupPrefix + space_backup.IndexDir + "99999999999999999999-NOTAULID",
	}
	for _, key := range keys {
		if err := client.PutObject(ctx, "", key, []byte("x"), "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
	}

	// Pick seqno 10.
	newest, err := space_backup.NewestIndexKey(ctx, client, "", backupPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if newest != keys[0] {
		t.Fatalf("newest index %q, want %q", newest, keys[0])
	}

	// Refuse a prefix holding no index.
	if _, err := space_backup.NewestIndexKey(ctx, client, "", "other/"); err == nil {
		t.Fatal("found an index under an empty prefix")
	}
}

// TestIndexKeyOf checks the accepted forms of a snapshot name.
func TestIndexKeyOf(t *testing.T) {
	// Accept the name with and without its folder.
	name := strings.TrimPrefix(space_backup.IndexKey("", 7), space_backup.IndexDir)
	for _, in := range []string{name, space_backup.IndexDir + name} {
		key, err := space_backup.IndexKeyOf(backupPrefix, in)
		if err != nil || key != backupPrefix+space_backup.IndexDir+name {
			t.Fatalf("IndexKeyOf(%q) = %q, %v", in, key, err)
		}
	}

	// Refuse a path out of the folder and a malformed name.
	for _, in := range []string{"../packs/x", "7-" + name, ""} {
		if _, err := space_backup.IndexKeyOf(backupPrefix, in); err == nil {
			t.Fatalf("IndexKeyOf accepted %q", in)
		}
	}
}

// TestUnsealWithPem checks that the sealed entity key unseals an index and
// another key does not.
func TestUnsealWithPem(t *testing.T) {
	// Seal a snapshot to one entity key.
	fx := newBackupFixture(t)
	sealed, err := space_backup.Seal(fx.snapshot(t), "account", "entity", []crypto.PubKey{fx.pub})
	if err != nil {
		t.Fatal(err)
	}
	index := &space_backup.Index{}
	if err := index.UnmarshalVT(sealed); err != nil {
		t.Fatal(err)
	}

	// Unseal it with the entity key's PEM.
	pem, err := keypem.MarshalPrivKeyPem(fx.priv)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := space_backup.UnsealWithPem(index, pem)
	if err != nil {
		t.Fatal(err)
	}
	if !space_backup.SameRoots(snapshot, fx.snapshot(t)) {
		t.Fatal("unsealed snapshot names other roots")
	}

	// Refuse another key and a file holding no key.
	other, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPem, err := keypem.MarshalPrivKeyPem(other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := space_backup.UnsealWithPem(index, otherPem); err == nil {
		t.Fatal("another key unsealed the index")
	}
	if _, err := space_backup.UnsealWithPem(index, []byte("not a key")); err == nil {
		t.Fatal("a file with no key unsealed the index")
	}
}
