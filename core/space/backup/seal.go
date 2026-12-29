package space_backup

import (
	"crypto/rand"
	"crypto/sha256"
	"slices"
	"strings"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/envelope"
	"github.com/s4wave/spacewave/net/peer"
)

// envelopeContext separates backup indexes from Session and SharedObject
// envelopes.
const envelopeContext = "Spacewave SpaceBackup index v1"

// Seal encrypts the snapshot to the account entity's public keys, one share
// per key, so each key alone unlocks it. The cleartext header names the
// account and the entity, which a restore needs to derive a password key.
func Seal(snapshot *Snapshot, accountID, entityID string, recipients []crypto.PubKey) ([]byte, error) {
	// Validate and canonicalize the snapshot, scrubbing plaintext once sealed.
	if snapshot == nil || accountID == "" || entityID == "" || len(recipients) == 0 {
		return nil, errors.New("backup snapshot and entity recipients are required")
	}
	if err := ValidateSnapshotSecrets(snapshot); err != nil {
		return nil, err
	}
	canonical := canonicalSnapshot(snapshot)
	defer ScrubSnapshotSecrets(canonical)
	data, err := canonical.MarshalVT()
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(data)

	// Grant each entity keypair one share with a threshold of one share.
	grants := make([]*envelope.EnvelopeGrantConfig, len(recipients))
	for i := range recipients {
		grants[i] = &envelope.EnvelopeGrantConfig{ShareCount: 1, KeypairIndexes: []uint32{uint32(i)}} //nolint:gosec // a keypair count fits in uint32
	}
	env, err := envelope.BuildEnvelope(rand.Reader, envelopeContext, data, recipients, &envelope.EnvelopeConfig{Threshold: 0, GrantConfigs: grants})
	if err != nil {
		return nil, err
	}
	return (&Index{ProviderAccountId: accountID, EntityId: entityID, Envelope: env}).MarshalVT()
}

// Unseal recovers the snapshot of an index with any of the entity's private
// keys. It needs no device, Session or account state.
func Unseal(index *Index, keys []crypto.PrivKey) (*Snapshot, error) {
	// Unlock the envelope.
	if index.GetEnvelope().SizeVT() == 0 || len(keys) == 0 {
		return nil, errors.New("backup index and entity keys are required")
	}
	data, res, err := envelope.UnlockEnvelope(envelopeContext, index.GetEnvelope(), keys)
	if err != nil {
		return nil, err
	}
	if !res.GetSuccess() {
		return nil, errors.New("entity keys do not unlock this backup index")
	}
	defer scrub.Scrub(data)

	// Decode the snapshot and verify its World root and secret records.
	snapshot := &Snapshot{}
	if err := snapshot.UnmarshalVT(data); err != nil {
		return nil, err
	}
	if snapshot.GetWorld().GetRootRef().GetRootRef().GetEmpty() {
		return nil, errors.New("backup index names no world root")
	}
	if err := ValidateSnapshotSecrets(snapshot); err != nil {
		ScrubSnapshotSecrets(snapshot)
		return nil, err
	}
	return snapshot, nil
}

// recipientFingerprint identifies the account, the entity and the set of
// keys an index is sealed to, in any key order.
func recipientFingerprint(accountID, entityID string, recipients []crypto.PubKey) ([]byte, error) {
	// Name each key by its peer ID.
	ids := make([]string, len(recipients))
	for i, pub := range recipients {
		id, err := peer.IDFromPublicKey(pub)
		if err != nil {
			return nil, err
		}
		ids[i] = id.String()
	}

	// Hash the account, the entity and the sorted key IDs.
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(accountID + "\x00" + entityID + "\x00" + strings.Join(ids, "\x00")))
	return sum[:], nil
}
