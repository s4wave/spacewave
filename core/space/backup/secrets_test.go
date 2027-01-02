package space_backup_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/core/sobject"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
)

// TestSecretsSealingRedactionAndUnchangedPass verifies that authorized secrets
// are sealed inside Index.Envelope, never persisted in plaintext in local state
// or raw remote index bytes, hash into Published so unchanged passes make zero
// remote calls, and republish when a secret version changes.
func TestSecretsSealingRedactionAndUnchangedPass(t *testing.T) {
	// Prepare a fixture World, counting object store, and local backup state.
	ctx := t.Context()
	fx := newBackupFixture(t)
	objects := newCountingObjectStore()
	local := kvtx_inmem.NewStore()
	secretMaterial := []byte("-----BEGIN OPENSSH PRIVATE KEY-----\ntop-secret-ssh-key-v1\n-----END OPENSSH PRIVATE KEY-----\n")

	// Build a Snapshot containing one authorized Secret and one unauthorized SkippedSecret.
	snap := fx.snapshot(t)
	snap.Secrets = []*space_backup.SecretBackupEntry{
		{
			ObjectKey:            "secrets/ssh/id_ed25519",
			DisplayName:          "Work SSH Key",
			Kind:                 s4wave_secret.SecretKindSSHPrivateKey,
			NestedSharedObjectId: "01jsecret0000000000000001",
			Payload: &s4wave_secret.SecretPayload{
				Value:        bytes.Clone(secretMaterial),
				ContentType:  s4wave_secret.SSHPrivateKeyContentType,
				Version:      1,
				UpdatedAt:    timestamppb.New(time.Unix(1700000100, 0)),
				OwnerSpaceId: "space-1",
			},
		},
	}
	snap.SkippedSecrets = []*space_backup.SkippedSecret{
		{
			ObjectKey:            "secrets/other-device-only",
			DisplayName:          "Other Device Key",
			Kind:                 s4wave_secret.SecretKindAPIToken,
			NestedSharedObjectId: "01jsecret0000000000000002",
			Reason:               "secret: payload access denied: no valid grant",
		},
	}

	// Run the first pass and require an index publication.
	runPass := func(s *space_backup.Snapshot) (*space_backup.Outcome, error) {
		pass := &space_backup.Pass{
			Log:               fx.le,
			Snapshot:          s,
			Source:            fx.source,
			Local:             local,
			Destination:       "test-dest-secrets",
			Prefix:            backupPrefix,
			RootTypes:         optypes.BlockConstructors(ctx),
			ProviderAccountID: "account",
			EntityID:          "entity",
			Recipients:        []crypto.PubKey{fx.pub},
			Open: func(_ context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
				store := block_store_s3.NewPackStore(fx.le, objects, "", backupPrefix, &block_store_s3.PackStoreOptions{
					KeepPacks:  true,
					SoleWriter: true,
					Index:      index,
				})
				return store, objects, store.Close, nil
			},
		}
		return pass.Run(ctx, nil)
	}
	out1, err := runPass(snap)
	if err != nil {
		t.Fatalf("first pass: %v", err)
	}
	if out1.Unchanged || out1.Published == nil {
		t.Fatalf("expected published first pass, got %+v", out1)
	}
	if len(out1.Published.GetSecretsFingerprint()) != 32 {
		t.Fatalf("expected 32-byte secrets fingerprint, got %d bytes", len(out1.Published.GetSecretsFingerprint()))
	}
	if len(out1.Published.GetSnapshot().GetSecrets()) != 0 {
		t.Fatal("Published.Snapshot must never retain plaintext SecretBackupEntry records")
	}

	// Verify zero plaintext secret bytes were written anywhere in local kvtx or remote objects.
	tx, err := local.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	err = tx.ScanPrefix(ctx, nil, func(k, v []byte) error {
		if bytes.Contains(v, secretMaterial) || bytes.Contains(v, []byte("top-secret-ssh-key")) {
			t.Fatalf("local kvtx row %q contains plaintext secret bytes", string(k))
		}
		return nil
	})
	tx.Discard()
	if err != nil {
		t.Fatal(err)
	}
	for k, raw := range objects.objects {
		if bytes.Contains(raw, secretMaterial) || bytes.Contains(raw, []byte("top-secret-ssh-key")) {
			t.Fatalf("remote object %q contains unencrypted secret bytes", k)
		}
	}

	// Run a second pass with unchanged roots and secrets and require ZERO remote calls.
	objects.resetCounts()
	out2, err := runPass(snap)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if !out2.Unchanged {
		t.Fatal("expected second unchanged pass to short-circuit")
	}
	if objects.listCalls.Load() != 0 || objects.getCalls.Load() != 0 || objects.putCalls.Load() != 0 || objects.rangeCalls.Load() != 0 {
		t.Fatalf("unchanged pass made remote calls: list=%d get=%d put=%d range=%d",
			objects.listCalls.Load(), objects.getCalls.Load(), objects.putCalls.Load(), objects.rangeCalls.Load())
	}

	// Rotate the Secret payload without changing World roots and require a new Index.
	// Index keys of one seqno sort by the millisecond they were made in.
	time.Sleep(2 * time.Millisecond)
	rotatedMaterial := []byte("-----BEGIN OPENSSH PRIVATE KEY-----\ntop-secret-ssh-key-v2\n-----END OPENSSH PRIVATE KEY-----\n")
	snapV2 := snap.CloneVT()
	snapV2.Secrets[0].Payload.Value = bytes.Clone(rotatedMaterial)
	snapV2.Secrets[0].Payload.Version = 2
	out3, err := runPass(snapV2)
	if err != nil {
		t.Fatalf("rotated secret pass: %v", err)
	}
	if out3.Unchanged || out3.Published == nil {
		t.Fatalf("expected secret rotation to publish new index, got %+v", out3)
	}
	if bytes.Equal(out3.Published.GetSecretsFingerprint(), out1.Published.GetSecretsFingerprint()) {
		t.Fatal("expected secrets fingerprint to change after secret rotation")
	}

	// Unseal the newest index and verify both the rotated Secret and SkippedSecret.
	newestKey, err := space_backup.NewestIndexKey(ctx, objects, "", backupPrefix)
	if err != nil {
		t.Fatal(err)
	}
	index, err := space_backup.ReadIndex(ctx, objects, "", newestKey)
	if err != nil {
		t.Fatal(err)
	}
	unsealed, err := space_backup.Unseal(index, []crypto.PrivKey{fx.priv})
	if err != nil {
		t.Fatal(err)
	}
	if len(unsealed.GetSecrets()) != 1 || !bytes.Equal(unsealed.GetSecrets()[0].GetPayload().GetValue(), rotatedMaterial) {
		t.Fatalf("unsealed secret mismatch: %+v", unsealed.GetSecrets())
	}
	if unsealed.GetSecrets()[0].GetPayload().GetVersion() != 2 {
		t.Fatalf("unsealed secret version = %d, want 2", unsealed.GetSecrets()[0].GetPayload().GetVersion())
	}
	if len(unsealed.GetSkippedSecrets()) != 1 || unsealed.GetSkippedSecrets()[0].GetObjectKey() != "secrets/other-device-only" {
		t.Fatalf("unsealed skipped secrets mismatch: %+v", unsealed.GetSkippedSecrets())
	}

	// Verify ScrubSnapshotSecrets wipes payload bytes in memory.
	space_backup.ScrubSnapshotSecrets(unsealed)
	if bytes.Contains(unsealed.GetSecrets()[0].GetPayload().GetValue(), []byte("top-secret")) {
		t.Fatal("ScrubSnapshotSecrets did not clear secret payload bytes")
	}
}

// TestCollectSpaceSecretsExplicitDenialAndFailure verifies that unauthorized
// secrets are recorded explicitly in SkippedSecrets while unexpected storage
// errors fail the collection rather than silently dropping or corrupting data.
func TestCollectSpaceSecretsExplicitDenialAndFailure(t *testing.T) {
	// Write three spacewave/secret objects into the fixture World.
	ctx := t.Context()
	fx := newBackupFixture(t)
	wtx, err := fx.engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	writeSecretMeta := func(key, nestedID string) {
		sec := &s4wave_secret.Secret{
			DisplayName:          key,
			Kind:                 s4wave_secret.SecretKindSSHPrivateKey,
			NestedSharedObjectId: nestedID,
			Ref:                  sobject.NewSharedObjectRef("local", "acc", nestedID, nestedID),
		}
		obj, _, err := world.CreateWorldObject(ctx, wtx, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(sec, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := world_types.SetObjectType(ctx, wtx, key, s4wave_secret.SecretTypeID); err != nil {
			t.Fatal(err)
		}
	}
	writeSecretMeta("secrets/authorized", "nested-ok")
	writeSecretMeta("secrets/denied", "nested-denied")
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Collect with one authorized secret and one access-denied secret.
	rtx, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	entries, skipped, err := space_backup.CollectSpaceSecretsWithReader(ctx, rtx, func(_ context.Context, secret *s4wave_secret.Secret) (*s4wave_secret.SecretPayload, error) {
		if secret.GetNestedSharedObjectId() == "nested-denied" {
			return nil, s4wave_secret.ErrPayloadAccessDenied
		}
		return &s4wave_secret.SecretPayload{Value: []byte("valid-key"), Version: 3}, nil
	})
	if err != nil {
		t.Fatalf("CollectSpaceSecretsWithReader: %v", err)
	}
	if len(entries) != 1 || entries[0].GetObjectKey() != "secrets/authorized" {
		t.Fatalf("unexpected sealed entries: %+v", entries)
	}
	if len(skipped) != 1 || skipped[0].GetObjectKey() != "secrets/denied" || !strings.Contains(skipped[0].GetReason(), "access denied") {
		t.Fatalf("unexpected skipped entries: %+v", skipped)
	}

	// An unexpected read error must fail collection loudly rather than skipping.
	boom := errors.New("corrupt nested checkpoint")
	_, _, err = space_backup.CollectSpaceSecretsWithReader(ctx, rtx, func(_ context.Context, _ *s4wave_secret.Secret) (*s4wave_secret.SecretPayload, error) {
		return nil, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected hard error %v, got %v", boom, err)
	}

	// ValidateSnapshotSecrets rejects malformed, duplicate, or overlapping entries.
	validPayload := &s4wave_secret.SecretPayload{Value: []byte("v"), Version: 1}
	badCases := []*space_backup.Snapshot{
		{Secrets: []*space_backup.SecretBackupEntry{{ObjectKey: "", Payload: validPayload}}},
		{Secrets: []*space_backup.SecretBackupEntry{{ObjectKey: "k", Payload: nil}}},
		{Secrets: []*space_backup.SecretBackupEntry{{ObjectKey: "k", Payload: &s4wave_secret.SecretPayload{}}}},
		{Secrets: []*space_backup.SecretBackupEntry{{ObjectKey: "k", Payload: validPayload}, {ObjectKey: "k", Payload: validPayload}}},
		{SkippedSecrets: []*space_backup.SkippedSecret{{ObjectKey: "k", Reason: ""}}},
		{
			Secrets:        []*space_backup.SecretBackupEntry{{ObjectKey: "k", Payload: validPayload}},
			SkippedSecrets: []*space_backup.SkippedSecret{{ObjectKey: "k", Reason: "denied"}},
		},
	}
	for i, bad := range badCases {
		if err := space_backup.ValidateSnapshotSecrets(bad); err == nil {
			t.Fatalf("case %d: expected validation error", i)
		}
	}
}
