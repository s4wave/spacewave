package space_backup

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
)

// secretsFingerprintDomain separates Secret version fingerprints from other
// hashes.
const secretsFingerprintDomain = "Spacewave SpaceBackup secrets v1\x00"

// SecretPayloadReader reads the decrypted payload of one spacewave/secret
// object.
type SecretPayloadReader func(ctx context.Context, secret *s4wave_secret.Secret) (*s4wave_secret.SecretPayload, error)

// CollectSpaceSecrets lists every spacewave/secret object in ws and reads the
// nested SharedObject payload of each one the local peer is authorized to
// decrypt. Unauthorized secrets are returned in skipped with redacted metadata
// and their denial reason; malformed or unexpectedly unreadable secrets return
// an error rather than being silently dropped or corrupted.
func CollectSpaceSecrets(
	ctx context.Context,
	b bus.Bus,
	ws world.WorldState,
) ([]*SecretBackupEntry, []*SkippedSecret, error) {
	return CollectSpaceSecretsWithReader(ctx, ws, func(ctx context.Context, secret *s4wave_secret.Secret) (*s4wave_secret.SecretPayload, error) {
		return s4wave_secret.ReadSecretPayload(ctx, b, secret)
	})
}

// CollectSpaceSecretsWithReader lists every spacewave/secret object in ws and
// calls readPayload for each one. Results are sorted by object key.
func CollectSpaceSecretsWithReader(
	ctx context.Context,
	ws world.WorldState,
	readPayload SecretPayloadReader,
) ([]*SecretBackupEntry, []*SkippedSecret, error) {
	// Require a World state and payload reader before reading secrets.
	if ws == nil || readPayload == nil {
		return nil, nil, errors.New("world state and secret payload reader are required")
	}

	// Collect all spacewave/secret objects from the World snapshot.
	secrets, keys, err := world_types.ListCollectObjectsWithType[s4wave_secret.Secret](ctx, ws, s4wave_secret.SecretTypeID)
	if err != nil {
		return nil, nil, errors.Wrap(err, "list space secrets")
	}
	if len(keys) == 0 {
		return nil, nil, nil
	}

	// Pair and sort secrets by object key for deterministic sealing and hashing.
	type namedSecret struct {
		key    string
		secret *s4wave_secret.Secret
	}
	ordered := make([]namedSecret, len(keys))
	for i := range keys {
		ordered[i] = namedSecret{key: keys[i], secret: secrets[i]}
	}
	slices.SortFunc(ordered, func(a, b namedSecret) int {
		return cmp.Compare(a.key, b.key)
	})

	// Read each authorized secret and record explicitly denied ones.
	var entries []*SecretBackupEntry
	var skipped []*SkippedSecret
	for _, item := range ordered {
		if item.secret == nil || item.secret.GetRef().SizeVT() == 0 {
			return nil, nil, errors.Wrapf(s4wave_secret.ErrMissingSecretRef, "secret %s", item.key)
		}
		payload, err := readPayload(ctx, item.secret)
		if err != nil {
			if isSecretAccessDenied(err) {
				skipped = append(skipped, &SkippedSecret{
					ObjectKey:            item.key,
					DisplayName:          item.secret.GetDisplayName(),
					Kind:                 item.secret.GetKind(),
					NestedSharedObjectId: item.secret.GetNestedSharedObjectId(),
					Reason:               err.Error(),
				})
				continue
			}
			return nil, nil, errors.Wrapf(err, "read secret %s", item.key)
		}
		if payload.SizeVT() == 0 {
			return nil, nil, errors.Errorf("secret %s returned an empty payload", item.key)
		}
		entries = append(entries, &SecretBackupEntry{
			ObjectKey:            item.key,
			DisplayName:          item.secret.GetDisplayName(),
			Kind:                 item.secret.GetKind(),
			NestedSharedObjectId: item.secret.GetNestedSharedObjectId(),
			Payload:              payload.CloneVT(),
		})
	}
	return entries, skipped, nil
}

// isSecretAccessDenied reports whether err represents an explicit
// authorization denial on the nested SharedObject rather than corruption or an
// unexpected storage failure.
func isSecretAccessDenied(err error) bool {
	return errors.Is(err, s4wave_secret.ErrPayloadAccessDenied) ||
		errors.Is(err, sobject.ErrCannotDecode) ||
		errors.Is(err, sobject.ErrNotParticipant) ||
		errors.Is(err, sobject.ErrKeyEpochUnavailable) ||
		errors.Is(err, sobject.ErrKeyEpochUnreadable)
}

// ValidateSnapshotSecrets checks that every sealed and skipped secret entry in
// snapshot is well-formed, unique by object key, and non-overlapping.
func ValidateSnapshotSecrets(snapshot *Snapshot) error {
	// Skip validation for a nil snapshot; callers check the World root separately.
	if snapshot == nil {
		return nil
	}

	// Validate each sealed secret entry and reject duplicate keys.
	seen := make(map[string]struct{}, len(snapshot.GetSecrets())+len(snapshot.GetSkippedSecrets()))
	for _, entry := range snapshot.GetSecrets() {
		key := entry.GetObjectKey()
		if key == "" {
			return errors.New("backup secret entry has an empty object key")
		}
		if entry.GetPayload().SizeVT() == 0 {
			return errors.Errorf("backup secret %s has no payload", key)
		}
		if _, dup := seen[key]; dup {
			return errors.Errorf("backup snapshot lists secret %s more than once", key)
		}
		seen[key] = struct{}{}
	}

	// Validate each skipped secret entry and reject overlap with sealed secrets.
	for _, entry := range snapshot.GetSkippedSecrets() {
		key := entry.GetObjectKey()
		if key == "" {
			return errors.New("backup skipped secret has an empty object key")
		}
		if entry.GetReason() == "" {
			return errors.Errorf("backup skipped secret %s has no reason", key)
		}
		if _, dup := seen[key]; dup {
			return errors.Errorf("backup snapshot lists secret %s more than once", key)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// canonicalSnapshot returns a cloned Snapshot with its secrets and
// skipped_secrets sorted by object key.
func canonicalSnapshot(snapshot *Snapshot) *Snapshot {
	// Clone the snapshot so caller slices are never mutated in place.
	out := snapshot.CloneVT()
	if out == nil {
		return nil
	}
	slices.SortFunc(out.Secrets, func(a, b *SecretBackupEntry) int {
		return cmp.Compare(a.GetObjectKey(), b.GetObjectKey())
	})
	slices.SortFunc(out.SkippedSecrets, func(a, b *SkippedSecret) int {
		return cmp.Compare(a.GetObjectKey(), b.GetObjectKey())
	})
	return out
}

// SecretsFingerprint computes a deterministic SHA-256 digest of the snapshot's
// sealed Secret versions, metadata, payload digests, and skipped Secret
// records. It returns nil when the snapshot carries neither sealed nor skipped
// secrets so existing Published records without a fingerprint remain unchanged.
func SecretsFingerprint(snapshot *Snapshot) ([]byte, error) {
	// Validate before hashing so malformed entries fail explicitly.
	if err := ValidateSnapshotSecrets(snapshot); err != nil {
		return nil, err
	}
	secrets := snapshot.GetSecrets()
	skipped := snapshot.GetSkippedSecrets()
	if len(secrets) == 0 && len(skipped) == 0 {
		return nil, nil
	}

	// Sort shallow slice copies by object key without copying payload bytes.
	sortedSecrets := slices.Clone(secrets)
	slices.SortFunc(sortedSecrets, func(a, b *SecretBackupEntry) int {
		return cmp.Compare(a.GetObjectKey(), b.GetObjectKey())
	})
	sortedSkipped := slices.Clone(skipped)
	slices.SortFunc(sortedSkipped, func(a, b *SkippedSecret) int {
		return cmp.Compare(a.GetObjectKey(), b.GetObjectKey())
	})

	// Prepare length-delimited SHA-256 writers for canonical digesting.
	h := sha256.New()
	_, _ = h.Write([]byte(secretsFingerprintDomain))
	var numBuf [binary.MaxVarintLen64]byte
	writeUvarint := func(v uint64) {
		n := binary.PutUvarint(numBuf[:], v)
		_, _ = h.Write(numBuf[:n])
	}
	writeString := func(s string) {
		writeUvarint(uint64(len(s)))
		_, _ = h.Write([]byte(s))
	}

	// Hash each sealed secret's metadata, version, timestamp, and value digest.
	writeUvarint(uint64(len(sortedSecrets)))
	for _, entry := range sortedSecrets {
		payload := entry.GetPayload()
		writeString(entry.GetObjectKey())
		writeString(entry.GetDisplayName())
		writeString(entry.GetKind())
		writeString(entry.GetNestedSharedObjectId())
		writeUvarint(payload.GetVersion())
		writeString(payload.GetContentType())
		writeString(payload.GetOwnerSpaceId())
		ts := payload.GetUpdatedAt()
		writeUvarint(uint64(ts.GetSeconds())) //nolint:gosec // canonical bit pattern for digest
		writeUvarint(uint64(ts.GetNanos()))   //nolint:gosec // canonical bit pattern for digest
		valSum := sha256.Sum256(payload.GetValue())
		_, _ = h.Write(valSum[:])
	}

	// Hash each skipped secret's redacted metadata and reason.
	writeUvarint(uint64(len(sortedSkipped)))
	for _, entry := range sortedSkipped {
		writeString(entry.GetObjectKey())
		writeString(entry.GetDisplayName())
		writeString(entry.GetKind())
		writeString(entry.GetNestedSharedObjectId())
		writeString(entry.GetReason())
	}
	var sum [sha256.Size]byte
	return h.Sum(sum[:0]), nil
}

// RedactedSnapshot returns a clone of snapshot with all Secret payload entries
// removed, keeping only World roots, retained roots, and redacted skipped
// secret metadata safe for local persistence.
func RedactedSnapshot(snapshot *Snapshot) *Snapshot {
	// Return nil when no snapshot was provided.
	if snapshot == nil {
		return nil
	}

	// Copy non-secret roots and redacted skipped secret records in key order.
	redacted := &Snapshot{
		World:          snapshot.GetWorld().CloneVT(),
		RetainedRoots:  make([]*block.BlockRef, len(snapshot.GetRetainedRoots())),
		SkippedSecrets: make([]*SkippedSecret, len(snapshot.GetSkippedSecrets())),
	}
	for i, ref := range snapshot.GetRetainedRoots() {
		redacted.RetainedRoots[i] = ref.CloneVT()
	}
	for i, skipped := range snapshot.GetSkippedSecrets() {
		redacted.SkippedSecrets[i] = skipped.CloneVT()
	}
	slices.SortFunc(redacted.SkippedSecrets, func(a, b *SkippedSecret) int {
		return cmp.Compare(a.GetObjectKey(), b.GetObjectKey())
	})
	return redacted
}

// ScrubSnapshotSecrets zeros every sealed Secret payload value in snapshot.
func ScrubSnapshotSecrets(snapshot *Snapshot) {
	if snapshot == nil {
		return
	}
	for _, entry := range snapshot.GetSecrets() {
		scrub.Scrub(entry.GetPayload().GetValue())
	}
}
