package s4wave_sshhost

import (
	"context"
	"testing"
	"time"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	"github.com/s4wave/spacewave/testbed"
)

func TestValidateSshHostCredentialSecretsChecksSecretKinds(t *testing.T) {
	// Start a testbed for SSH Host credential validation.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Create Secrets with the expected SSH credential kinds and one mismatched kind.
	createSecretParent(ctx, t, tb.WorldState, "secrets/ssh/key", s4wave_secret.SecretKindSSHPrivateKey)
	createSecretParent(ctx, t, tb.WorldState, "secrets/ssh/password", s4wave_secret.SecretKindSSHPassword)
	createSecretParent(ctx, t, tb.WorldState, "secrets/ssh/passphrase", s4wave_secret.SecretKindSSHPassphrase)
	createSecretParent(ctx, t, tb.WorldState, "secrets/ssh/wrong", s4wave_secret.SecretKindProviderCredential)

	// Configure references to all three SSH credential Secrets.
	refs := &SshHostCredentialRefs{
		PrivateKeySecretObjectKey: "secrets/ssh/key",
		PasswordSecretObjectKey:   "secrets/ssh/password",
		PassphraseSecretObjectKey: "secrets/ssh/passphrase",
	}

	// Verify the SSH credential references accept the matching Secret kinds.
	if err := ValidateSshHostCredentialSecrets(ctx, tb.WorldState, refs); err != nil {
		t.Fatalf("ValidateSshHostCredentialSecrets: %v", err)
	}

	// Verify a private key reference rejects a provider credential Secret.
	refs.PrivateKeySecretObjectKey = "secrets/ssh/wrong"
	if err := ValidateSshHostCredentialSecrets(ctx, tb.WorldState, refs); err == nil {
		t.Fatal("expected mismatched SSH credential kind to fail")
	}

	// Verify a private key reference rejects a missing Secret.
	refs.PrivateKeySecretObjectKey = "secrets/ssh/missing"
	if err := ValidateSshHostCredentialSecrets(ctx, tb.WorldState, refs); err == nil {
		t.Fatal("expected missing SSH credential Secret to fail")
	}
}

func createSecretParent(
	ctx context.Context,
	t *testing.T,
	ws world.WorldState,
	objectKey string,
	kind string,
) {
	t.Helper()
	secret := &s4wave_secret.Secret{
		DisplayName: objectKey,
		Kind:        kind,
		CreatedAt:   timestamppb.New(time.Unix(100, 0)),
		UpdatedAt:   timestamppb.New(time.Unix(100, 0)),
	}
	{
		createdObject, _, err := world.CreateWorldObject(ctx, ws, objectKey, func(bcs *block.Cursor) error {
			bcs.SetBlock(secret, true)
			return nil
		})
		world.ReleaseObjectState(createdObject)
		if err != nil {
			t.Fatalf("CreateWorldObject %s: %v", objectKey, err)
		}
	}
	if err := world_types.SetObjectType(ctx, ws, objectKey, s4wave_secret.SecretTypeID); err != nil {
		t.Fatalf("SetObjectType %s: %v", objectKey, err)
	}
}
