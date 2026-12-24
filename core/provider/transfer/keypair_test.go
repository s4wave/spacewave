package provider_transfer_test

import (
	"bytes"
	"context"
	"testing"

	provider_transfer "github.com/s4wave/spacewave/core/provider/transfer"
	session_lock "github.com/s4wave/spacewave/core/session/lock"
	"github.com/s4wave/spacewave/db/volume"
	volume_store "github.com/s4wave/spacewave/db/volume/store"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
)

// TestKeypairTransfer verifies that TransferKeypair copies the private key
// from one volume to another, resulting in the same peer ID.
func TestKeypairTransfer(t *testing.T) {
	// Create independent source and target volumes for the key transfer.
	ctx := context.Background()
	srcTb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tgtTb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Verify that the source and target volumes start with distinct identities.
	srcVol := srcTb.Volume
	tgtVol := tgtTb.Volume
	srcPeerID := srcVol.GetPeerID()
	tgtPeerID := tgtVol.GetPeerID()
	if srcPeerID == tgtPeerID {
		t.Fatal("source and target should have different peer IDs initially")
	}

	// Copy the source peer identity into the target volume.
	if err := provider_transfer.TransferKeypair(ctx, srcVol, tgtVol); err != nil {
		t.Fatal(err)
	}

	// Load the stored key from the target volume to verify the transfer.
	tgtStore, ok := tgtVol.(volume_store.Store)
	if !ok {
		t.Fatal("target volume does not implement Store")
	}
	storedKey, err := tgtStore.LoadPeerPriv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if storedKey == nil {
		t.Fatal("expected non-nil stored key")
	}

	// Verify that the stored target key identifies the source peer.
	storedPeerID, err := peer.IDFromPrivateKey(storedKey)
	if err != nil {
		t.Fatal(err)
	}
	if storedPeerID != srcPeerID {
		t.Fatalf("expected stored peer ID %s to match source %s", storedPeerID, srcPeerID)
	}
}

// TestRekeyAutoUnlockSessions verifies that RekeyAutoUnlockSessions keeps
// auto-unlock session keys decryptable under the migrated volume peer key.
func TestRekeyAutoUnlockSessions(t *testing.T) {
	// Create independent source and target volumes.
	ctx := t.Context()
	srcTb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tgtTb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Store an auto-unlock session key encrypted with the target's initial volume key.
	const objStoreID = "p/spacewave/acct-1/sess"
	handle, _, diRef, err := volume.ExBuildObjectStoreAPI(ctx, tgtTb.Bus, false, objStoreID, tgtTb.Volume.GetID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer diRef.Release()
	oldPeer, err := tgtTb.Volume.GetPeer(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	oldPriv, err := oldPeer.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	oldStorageKey, err := session_lock.DeriveStorageKey(oldPriv)
	if err != nil {
		t.Fatal(err)
	}
	secretPEM := []byte("-----BEGIN PRIVATE KEY-----\ntest-session-key\n-----END PRIVATE KEY-----\n")
	encOld, err := session_lock.EncryptAutoUnlock(oldStorageKey, secretPEM)
	if err != nil {
		t.Fatal(err)
	}
	if err := session_lock.WriteAutoUnlock(ctx, handle.GetObjectStore(), "sess-1", encOld); err != nil {
		t.Fatal(err)
	}

	// Rekey the target's auto-unlock sessions and migrate the source keypair,
	// twice as a transfer that failed later and ran again does.
	for range 2 {
		if err := provider_transfer.RekeyAutoUnlockSessions(ctx, tgtTb.Bus, objStoreID, srcTb.Volume, tgtTb.Volume); err != nil {
			t.Fatal(err)
		}
	}

	// Verify the stored session key decrypts under the source volume's storage key.
	srcPeer, err := srcTb.Volume.GetPeer(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	srcPriv, err := srcPeer.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	newStorageKey, err := session_lock.DeriveStorageKey(srcPriv)
	if err != nil {
		t.Fatal(err)
	}
	encNew, found, err := session_lock.ReadAutoUnlockKey(ctx, handle.GetObjectStore(), "sess-1")
	if err != nil || !found {
		t.Fatalf("read rekeyed auto-unlock key: found=%v err=%v", found, err)
	}
	gotPEM, err := session_lock.DecryptAutoUnlock(newStorageKey, encNew)
	if err != nil {
		t.Fatalf("decrypt with new volume key: %v", err)
	}
	if !bytes.Equal(gotPEM, secretPEM) {
		t.Fatalf("decrypted PEM mismatch: got %q, want %q", gotPEM, secretPEM)
	}
}
