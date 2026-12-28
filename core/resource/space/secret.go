package resource_space

import (
	"context"

	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	provider "github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	space "github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// checkSecretCaller refuses a plugin outside the host set unless this Space
// loaded it. The core root's plugin caller filter admits a Secret call from a
// plugin the Device grants in the Space its binding selects, but cannot see
// which Space a Resource serves. This check binds the grant to this Space.
func (r *SpaceResource) checkSecretCaller(ctx context.Context) error {
	caller := bldr_plugin.PluginCallerFromContext(ctx)
	if caller == nil || caller.GetHostSet() {
		return nil
	}
	if caller.GetBindingKey() != space.SpaceEngineId(r.space.GetSharedObjectRef()) {
		return errors.Errorf("plugin %q is not bound to this Space", caller.GetPluginId())
	}
	return nil
}

// CreateSecret creates a Secret object and grants an optional reader key.
func (r *SpaceResource) CreateSecret(
	ctx context.Context,
	req *s4wave_space.CreateSecretRequest,
) (*s4wave_space.CreateSecretResponse, error) {
	// Validate the caller, Secret identity, kind, and mounted provider reference.
	if err := r.checkSecretCaller(ctx); err != nil {
		return nil, err
	}
	if req.GetObjectKey() == "" {
		return nil, errors.New("object_key cannot be empty")
	}
	if req.GetKind() == "" {
		return nil, errors.New("kind cannot be empty")
	}
	ref := r.space.GetSharedObjectRef()
	if ref.GetProviderResourceRef().SizeVT() == 0 {
		return nil, errors.New("space shared object ref is missing")
	}

	// Resolve the Secret participant role and optional reader public key.
	role := req.GetParticipantRole()
	if role == sobject.SOParticipantRole_SOParticipantRole_UNKNOWN {
		role = sobject.SOParticipantRole_SOParticipantRole_READER
	}
	if role != sobject.SOParticipantRole_SOParticipantRole_READER && role != sobject.SOParticipantRole_SOParticipantRole_WRITER {
		return nil, errors.New("Secret participant role must be reader or writer")
	}
	var reader secretPeer
	if len(req.GetReaderPublicKeyPem()) != 0 {
		pub, err := keypem.ParsePubKeyPem(req.GetReaderPublicKeyPem())
		if err != nil {
			return nil, errors.Wrap(err, "parse reader public key PEM")
		}
		if pub == nil {
			return nil, errors.New("reader public key PEM did not contain a public key")
		}
		reader, err = r.secretPeerFromKey(ctx, pub)
		if err != nil {
			return nil, errors.Wrap(err, "resolve reader")
		}
	}

	// Acquire the provider account that will store the Secret.
	provRef := ref.GetProviderResourceRef()
	provAcc, relProvAcc, err := provider.ExAccessProviderAccount(
		ctx,
		r.b,
		provRef.GetProviderId(),
		provRef.GetProviderAccountId(),
		false,
		nil,
	)
	if err != nil {
		return nil, err
	}
	if provAcc == nil {
		return nil, errors.Errorf("provider account %s/%s not found", provRef.GetProviderId(), provRef.GetProviderAccountId())
	}
	defer relProvAcc.Release()

	// Create the Secret through the provider shared object feature.
	soProvider, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		return nil, err
	}
	secret, err := s4wave_secret.CreateSecret(ctx, r.b, soProvider, r.space.GetWorldEngine(), s4wave_secret.CreateSecretOptions{
		ObjectKey:   req.GetObjectKey(),
		SpaceID:     r.space.GetSharedObjectRef().GetProviderResourceRef().GetId(),
		DisplayName: req.GetDisplayName(),
		Kind:        req.GetKind(),
		ContentType: req.GetContentType(),
		Value:       req.GetValue(),
	})
	if err != nil {
		return nil, err
	}
	if reader.id != "" {
		if _, _, err := s4wave_secret.AddSecretParticipant(
			ctx,
			r.b,
			secret,
			reader.id.String(),
			reader.pub,
			reader.bundle,
			role,
			"",
		); err != nil {
			return nil, errors.Wrap(err, "grant reader")
		}
	}
	return &s4wave_space.CreateSecretResponse{Secret: secret}, nil
}

// ReadSecretPayload reads a Secret payload under the mounted session authority.
func (r *SpaceResource) ReadSecretPayload(
	ctx context.Context,
	req *s4wave_space.ReadSecretPayloadRequest,
) (*s4wave_space.ReadSecretPayloadResponse, error) {
	// Require the caller, the Secret identity and mounted Session authority.
	if err := r.checkSecretCaller(ctx); err != nil {
		return nil, err
	}
	if req.GetObjectKey() == "" {
		return nil, errors.New("object_key cannot be empty")
	}
	if r.sessionPeerID == "" {
		return nil, errors.New("space session peer id is unavailable")
	}

	// Open a World snapshot for the Secret identity.
	wtx, err := r.space.GetWorldEngine().NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer wtx.Discard()

	// Read the typed Secret and its payload under the Session grant.
	if err := world_types.CheckObjectType(ctx, wtx, req.GetObjectKey(), s4wave_secret.SecretTypeID); err != nil {
		return nil, err
	}
	secret, err := world.LookupObjectBody[s4wave_secret.Secret](ctx, wtx, req.GetObjectKey())
	if err != nil {
		return nil, err
	}
	bound, err := r.bindSecret(ctx, secret)
	if err != nil {
		return nil, err
	}
	payload, err := s4wave_secret.ReadSecretPayloadForPeer(
		ctx,
		r.b,
		bound,
		req.GetExpectedKind(),
		r.sessionPeerID,
	)
	if err != nil {
		return nil, err
	}
	return &s4wave_space.ReadSecretPayloadResponse{
		Secret:  secret.CloneVT(),
		Payload: payload,
	}, nil
}

// WriteSecretPayload replaces a Secret payload under the mounted session writer grant.
func (r *SpaceResource) WriteSecretPayload(ctx context.Context, req *s4wave_space.WriteSecretPayloadRequest) (*s4wave_space.WriteSecretPayloadResponse, error) {
	// Check the caller, then read the existing Secret identity from the parent World.
	if err := r.checkSecretCaller(ctx); err != nil {
		return nil, err
	}
	if req.GetObjectKey() == "" {
		return nil, errors.New("object_key cannot be empty")
	}
	tx, err := r.space.GetWorldEngine().NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	if err := world_types.CheckObjectType(ctx, tx, req.GetObjectKey(), s4wave_secret.SecretTypeID); err != nil {
		return nil, err
	}
	secret, err := world.LookupObjectBody[s4wave_secret.Secret](ctx, tx, req.GetObjectKey())
	if err != nil {
		return nil, err
	}

	// Delegate payload authority and persistence to the Secret component.
	bound, err := r.bindSecret(ctx, secret)
	if err != nil {
		return nil, err
	}
	if err := s4wave_secret.WriteSecretPayloadForPeer(ctx, r.b, bound, req.GetExpectedKind(), r.sessionPeerID, req.GetContentType(), req.GetValue()); err != nil {
		return nil, err
	}
	return &s4wave_space.WriteSecretPayloadResponse{}, nil
}

// AddSecretParticipant grants a peer access to an existing Secret, signed by
// the mounted session.
func (r *SpaceResource) AddSecretParticipant(ctx context.Context, req *s4wave_space.AddSecretParticipantRequest) (*s4wave_space.AddSecretParticipantResponse, error) {
	// Validate the Secret identity, target peer, and role.
	if req.GetObjectKey() == "" {
		return nil, errors.New("object_key cannot be empty")
	}
	peerID, err := peer.IDB58Decode(req.GetPeerId())
	if err != nil {
		return nil, errors.Wrap(err, "parse peer id")
	}
	target, err := r.secretPeerFromID(ctx, peerID)
	if err != nil {
		return nil, errors.Wrap(err, "resolve peer public key")
	}
	role := req.GetParticipantRole()
	if role == sobject.SOParticipantRole_SOParticipantRole_UNKNOWN {
		role = sobject.SOParticipantRole_SOParticipantRole_READER
	}
	if role != sobject.SOParticipantRole_SOParticipantRole_READER && role != sobject.SOParticipantRole_SOParticipantRole_WRITER {
		return nil, errors.New("Secret participant role must be reader or writer")
	}

	// Read the existing Secret identity from the parent World.
	tx, err := r.space.GetWorldEngine().NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	if err := world_types.CheckObjectType(ctx, tx, req.GetObjectKey(), s4wave_secret.SecretTypeID); err != nil {
		return nil, err
	}
	secret, err := world.LookupObjectBody[s4wave_secret.Secret](ctx, tx, req.GetObjectKey())
	if err != nil {
		return nil, err
	}

	// Grant the peer on the Secret's nested SharedObject, raising a lower
	// role. The response reports the outcome and the role the peer holds.
	bound, err := r.bindSecret(ctx, secret)
	if err != nil {
		return nil, err
	}
	outcome, held, err := s4wave_secret.AddSecretParticipant(ctx, r.b, bound, target.id.String(), target.pub, target.bundle, role, "")
	if err != nil {
		return nil, errors.Wrap(err, "grant peer")
	}
	return &s4wave_space.AddSecretParticipantResponse{Outcome: outcome, ParticipantRole: held}, nil
}

// secretPeer is a peer a Secret can be granted to.
type secretPeer struct {
	id  peer.ID
	pub crypto.PubKey
	// bundle is the key bundle id hashes, or nil when id embeds pub.
	bundle *peer.PeerKeyBundle
}

// secretPeerFromID returns the peer named id. An ID that embeds no key must
// belong to a member of the Space, whose config chain records its bundle.
func (r *SpaceResource) secretPeerFromID(ctx context.Context, id peer.ID) (secretPeer, error) {
	pub, err := id.ExtractPublicKey()
	if err == nil {
		return secretPeer{id: id, pub: pub}, nil
	}
	if !errors.Is(err, peer.ErrNoPublicKey) {
		return secretPeer{}, err
	}
	return r.findSpaceMember(ctx, func(member peer.ID, _ crypto.PubKey) bool { return member == id })
}

// secretPeerFromKey returns the peer that signs with pub. A key that no peer
// ID embeds must belong to a member of the Space, as in secretPeerFromID.
func (r *SpaceResource) secretPeerFromKey(ctx context.Context, pub crypto.PubKey) (secretPeer, error) {
	if pub.Type() == crypto.KeyType_MLDSA65 {
		return r.findSpaceMember(ctx, func(_ peer.ID, member crypto.PubKey) bool { return member.Equals(pub) })
	}
	id, err := peer.IDFromPublicKey(pub)
	if err != nil {
		return secretPeer{}, errors.Wrap(err, "derive peer id")
	}
	return secretPeer{id: id, pub: pub}, nil
}

// findSpaceMember returns the mounted Session or the first other member of the
// Space with a recorded key bundle that match accepts. The Session's own
// bundle comes first because the account enrolls a Session into a new Space in
// the background, and only while its transport runs.
func (r *SpaceResource) findSpaceMember(ctx context.Context, match func(id peer.ID, pub crypto.PubKey) bool) (secretPeer, error) {
	// Prefer the mounted Session's own bundle.
	if own := r.sessionKeyBundle; own.SizeVT() != 0 {
		pub, _, err := own.Verify()
		if err != nil {
			return secretPeer{}, errors.Wrap(err, "verify the session key bundle")
		}
		id, err := peer.BundleHashID(own)
		if err != nil {
			return secretPeer{}, err
		}
		if match(id, pub) {
			return secretPeer{id: id, pub: pub, bundle: own}, nil
		}
	}

	// Mount the Space's SharedObject, which holds the config chain.
	so, ref, err := sobject.ExMountSharedObject(ctx, r.b, r.space.GetSharedObjectRef(), false, nil)
	if err != nil {
		return secretPeer{}, errors.Wrap(err, "mount Space")
	}
	defer ref.Release()
	host, ok := so.(sobject.InviteHost)
	if !ok {
		return secretPeer{}, errors.New("the Space does not hold its members' keys")
	}

	// Read the member's bundle and signing key from the chain.
	var pub crypto.PubKey
	id, bundle, err := sobject.FindParticipantBundle(ctx, host.GetSOHost(), func(id peer.ID, member crypto.PubKey) bool {
		pub = member
		return match(id, member)
	})
	if err != nil {
		return secretPeer{}, err
	}
	return secretPeer{id: id, pub: pub, bundle: bundle}, nil
}

// bindSecret returns secret with its nested ref in the account that holds the
// Space. A Secret another account created records that account, which this
// Session's provider does not hold, so the account enrolls into the nested
// object through the Space first. A ref from another provider is unchanged.
func (r *SpaceResource) bindSecret(ctx context.Context, secret *s4wave_secret.Secret) (*s4wave_secret.Secret, error) {
	// Keep a ref that already selects the Space's account.
	spaceRef := r.space.GetSharedObjectRef().GetProviderResourceRef()
	nestedRef := secret.GetRef().GetProviderResourceRef()
	if spaceRef == nil ||
		nestedRef == nil ||
		nestedRef.GetProviderId() != spaceRef.GetProviderId() ||
		nestedRef.GetProviderAccountId() == spaceRef.GetProviderAccountId() {
		return secret, nil
	}

	// Acquire the provider account that holds the Space.
	provAcc, relProvAcc, err := provider.ExAccessProviderAccount(ctx, r.b, spaceRef.GetProviderId(), spaceRef.GetProviderAccountId(), false, nil)
	if err != nil {
		return nil, err
	}
	if provAcc == nil {
		return nil, errors.Errorf("provider account %s/%s not found", spaceRef.GetProviderId(), spaceRef.GetProviderAccountId())
	}
	defer relProvAcc.Release()
	enroller, ok := provAcc.(sobject.ParticipantObjectEnroller)
	if !ok {
		return secret, nil
	}

	// Enroll into the nested object and read it under this account.
	ref, err := enroller.EnrollParticipantObject(ctx, nestedRef.GetId(), s4wave_secret.NewSharedObjectMeta(), spaceRef.GetId())
	if err != nil {
		return nil, errors.Wrap(err, "enroll in the Secret")
	}
	bound := secret.CloneVT()
	bound.Ref = ref
	return bound, nil
}

// DeleteSecret deletes the Secret at a key: the payload copy in the mounted
// Space's own account, then its name, under the same mounted Space authority as
// CreateSecret. No other account is opened, including the accounts of other
// sessions on this device.
func (r *SpaceResource) DeleteSecret(ctx context.Context, req *s4wave_space.DeleteSecretRequest) (*s4wave_space.DeleteSecretResponse, error) {
	// Require the Secret identity.
	if req.GetObjectKey() == "" {
		return nil, errors.New("object_key cannot be empty")
	}

	// Delete it through the Secret component, in the accounts this mount holds.
	held := r.heldAccounts()
	spaceID := r.space.GetSharedObjectRef().GetProviderResourceRef().GetId()
	res, err := s4wave_secret.DeleteSecret(ctx, r.b, r.space.GetWorldEngine(), spaceID, req.GetObjectKey(), held)
	if err != nil {
		return nil, err
	}
	return &s4wave_space.DeleteSecretResponse{
		Found:          res.Found,
		Removed:        res.Removed,
		OthersMayExist: res.OthersMayExist,
	}, nil
}

// heldAccounts returns the account holding the Space, which is the account of
// the session that mounted it. Another session on this device belongs to
// another person's account, and a delete never opens it: a copy there is that
// session's to remove, and the delete reports that a copy may remain.
func (r *SpaceResource) heldAccounts() []*provider.ProviderResourceRef {
	return []*provider.ProviderResourceRef{r.space.GetSharedObjectRef().GetProviderResourceRef()}
}
