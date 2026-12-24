package resource_session_test

import (
	"crypto/rand"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/core/provider"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/confparse"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/sirupsen/logrus"
)

// secretGrantSpace is a Space body over one engine and SharedObject reference.
type secretGrantSpace struct {
	ref    *sobject.SharedObjectRef
	engine world.Engine
}

func (b *secretGrantSpace) GetWorldEngine() world.Engine                 { return b.engine }
func (b *secretGrantSpace) GetWorldEngineID() string                     { return "secret-grant-engine" }
func (b *secretGrantSpace) GetWorldEngineBucketID() string               { return "secret-grant-bucket" }
func (b *secretGrantSpace) GetSharedObjectRef() *sobject.SharedObjectRef { return b.ref }
func (b *secretGrantSpace) GetSharedObject() sobject.SharedObject        { return nil }

// TestPostQuantumSessionStoresAndReadsSecrets covers a new local account, whose
// Session has a post-quantum key by default: the Session stores a credential
// readable by its own key, is granted one by peer ID, and reads both. Another
// member is granted by peer ID alone, and a peer outside the Space is refused.
func TestPostQuantumSessionStoresAndReadsSecrets(t *testing.T) {
	// Mount a new default Session and create a Space on its account.
	t.Setenv("SPACEWAVE_PQ_DEFAULT_KEYS", "")
	ctx := t.Context()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	account := env.accessAccount(ctx, t, sessRef)
	sess, sessRel, err := session.ExMountSession(ctx, env.tb.Bus, sessRef, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessRel.Release()
	if _, err := sess.GetPeerId().ExtractPublicKey(); err == nil {
		t.Fatal("the default Session's peer ID embeds its key")
	}
	env.createSpaceOnAccount(ctx, t, account, "Vault")

	// Serve the Space to the Session.
	provRef := sessRef.GetProviderResourceRef()
	ref := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{ProviderId: provRef.GetProviderId(), ProviderAccountId: provRef.GetProviderAccountId(), Id: "vault-id"},
		BlockStoreId:        "vault-id",
	}
	space := resource_space.NewSpaceResourceWithSessionPeerID(
		logrus.NewEntry(logrus.StandardLogger()), env.tb.Bus, &secretGrantSpace{ref: ref, engine: env.tb.Engine}, sess.GetPeerId().String(),
	)
	space.SetSessionKeyBundle(session.GetSessionKeyBundle(sess))

	// Store a credential readable by the Session's own public key.
	pem, err := confparse.MarshalPublicKeyPEM(sess.GetPrivKey().GetPublic())
	if err != nil {
		t.Fatal(err)
	}
	kind := s4wave_secret.SecretKindProviderCredential
	if _, err := space.CreateSecret(ctx, &s4wave_space.CreateSecretRequest{ObjectKey: "secrets/own", Kind: kind, Value: []byte("own"), ReaderPublicKeyPem: pem}); err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}

	// Grant a second Secret to the Session by its peer ID alone.
	if _, err := space.CreateSecret(ctx, &s4wave_space.CreateSecretRequest{ObjectKey: "secrets/granted", Kind: kind, Value: []byte("granted")}); err != nil {
		t.Fatal(err)
	}
	if _, err := space.AddSecretParticipant(ctx, &s4wave_space.AddSecretParticipantRequest{ObjectKey: "secrets/granted", PeerId: sess.GetPeerId().String()}); err != nil {
		t.Fatalf("AddSecretParticipant: %v", err)
	}
	for _, name := range []string{"own", "granted"} {
		read, err := space.ReadSecretPayload(ctx, &s4wave_space.ReadSecretPayloadRequest{ObjectKey: "secrets/" + name, ExpectedKind: kind})
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if got := string(read.GetPayload().GetValue()); got != name {
			t.Fatalf("read %s: got %q", name, got)
		}
	}

	// Add another post-quantum member to the Space. Its key is known only from
	// the Space's config chain.
	memberPriv, _, memberBundle, member, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	so, soRel, err := sobject.ExMountSharedObject(ctx, env.tb.Bus, ref, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer soRel.Release()
	host := so.(sobject.InviteHost)
	grant := &s4wave_space.AddSecretParticipantRequest{ObjectKey: "secrets/granted", PeerId: member.String()}
	if _, err := space.AddSecretParticipant(ctx, grant); !errors.Is(err, sobject.ErrNoParticipantKey) {
		t.Fatalf("grant before joining: %v", err)
	}
	reader := sobject.SOParticipantRole_SOParticipantRole_READER
	if _, _, _, err := sobject.AddSOParticipantWithBundle(ctx, host.GetSOHost(), so.GetSharedObjectID(), host.GetPrivKey(), so.GetPeerID().String(), member.String(), memberPriv.GetPublic(), memberBundle, reader, "", "", nil); err != nil {
		t.Fatal(err)
	}
	resp, err := space.AddSecretParticipant(ctx, grant)
	if err != nil {
		t.Fatalf("grant a member: %v", err)
	}
	if resp.GetOutcome() != sobject.SOParticipantAddOutcome_SOParticipantAddOutcome_ADDED {
		t.Fatalf("grant a member: outcome %v", resp.GetOutcome())
	}

	// A member that left is refused, though the chain still records its key.
	if removed, err := sobject.RemoveSOParticipant(ctx, host.GetSOHost(), member.String(), host.GetPrivKey(), nil); err != nil || !removed {
		t.Fatalf("remove the member: %v %v", removed, err)
	}
	grant.ObjectKey = "secrets/own"
	if _, err := space.AddSecretParticipant(ctx, grant); !errors.Is(err, sobject.ErrNoParticipantKey) {
		t.Fatalf("grant after leaving: %v", err)
	}
}
