package provider_graph

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

const (
	// PredicateAccount links a Session or EntityKeypair to its owning Account.
	PredicateAccount = "provider/account"
	// PredicateOwner links a SharedObject or BlockStore to its owning Account.
	PredicateOwner = "provider/owner"
	// PredicateProviderAccount links the root Provider to each Account.
	PredicateProviderAccount = "provider/has-account"
	// PredicateBlockStore links a SharedObject to its backing BlockStore.
	PredicateBlockStore = "provider/block-store"
)

// ProviderKey returns the World object key for a Provider root.
func ProviderKey(providerID string) string { return "providers/" + providerID }

// AccountKey returns the World object key for an Account (matching WORLD-GRAPH.md).
func AccountKey(accountID string) string { return "accounts/" + accountID }

// SessionKey returns the World object key for a Session (matching WORLD-GRAPH.md).
func SessionKey(peerID string) string { return "sessions/" + peerID }

// KeypairKey returns the World object key for an EntityKeypair (matching WORLD-GRAPH.md).
func KeypairKey(peerID string) string { return "keypairs/" + peerID }

// SharedObjectKey returns the World object key for a SharedObject (matching WORLD-GRAPH.md).
func SharedObjectKey(objectID string) string { return "spaces/" + objectID }

// BlockStoreKey returns the World object key for a BlockStore (matching WORLD-GRAPH.md).
func BlockStoreKey(blockStoreID string) string { return "blockstores/" + blockStoreID }

// Snapshot holds one complete, secret-free point-in-time view of a Provider's
// accounts, sessions, keypairs, SharedObjects, and block stores for projection
// into a typed World.
type Snapshot struct {
	// Provider is the root provider record.
	Provider *Provider
	// Accounts lists all accounts hosted by the provider.
	Accounts []*Account
	// Sessions lists all enrolled sessions across accounts.
	Sessions []*Session
	// Keypairs lists all public entity keypairs across accounts.
	Keypairs []*EntityKeypair
	// SharedObjects lists all Spaces/SharedObjects hosted by the provider.
	SharedObjects []*SharedObject
	// BlockStores lists all block stores hosted or placed by the provider.
	BlockStores []*BlockStore
}

// ProjectSnapshot writes a Snapshot into a World in one transaction, setting
// typed ObjectTypes and directed graph quads matching spacewave-cloud's
// WORLD-GRAPH.md topology (Provider -> Account, Session/Keypair -> Account,
// SharedObject/BlockStore -> Account, SharedObject -> BlockStore).
func ProjectSnapshot(ctx context.Context, ws world.WorldState, snap *Snapshot, now time.Time) error {
	// Validate the root provider record before mutating the World.
	if snap == nil || snap.Provider == nil || snap.Provider.GetProviderId() == "" {
		return errors.New("provider graph snapshot requires a provider with provider_id")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ts := timestamppb.New(now.UTC())
	prov := snap.Provider.CloneVT()
	if prov.GetUpdatedAt() == nil {
		prov.UpdatedAt = ts
	}
	provKey := ProviderKey(prov.GetProviderId())
	if err := upsertTypedObject(ctx, ws, provKey, ProviderTypeID, prov); err != nil {
		return err
	}

	// Project each Account and link it from the Provider root.
	for _, acct := range snap.Accounts {
		if acct == nil || acct.GetAccountId() == "" {
			continue
		}
		key := AccountKey(acct.GetAccountId())
		if err := upsertTypedObject(ctx, ws, key, AccountTypeID, acct); err != nil {
			return err
		}
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(provKey, PredicateProviderAccount, key, "")); err != nil {
			return err
		}
	}

	// Project each Session and link it to its Account.
	for _, sess := range snap.Sessions {
		if sess == nil || sess.GetPeerId() == "" {
			continue
		}
		key := SessionKey(sess.GetPeerId())
		if err := upsertTypedObject(ctx, ws, key, SessionTypeID, sess); err != nil {
			return err
		}
		if sess.GetAccountId() != "" {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, PredicateAccount, AccountKey(sess.GetAccountId()), "")); err != nil {
				return err
			}
		}
	}

	// Project each public EntityKeypair and link it to its Account.
	for _, kp := range snap.Keypairs {
		if kp == nil || kp.GetPeerId() == "" {
			continue
		}
		key := KeypairKey(kp.GetPeerId())
		if err := upsertTypedObject(ctx, ws, key, EntityKeypairTypeID, kp); err != nil {
			return err
		}
		if kp.GetAccountId() != "" {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, PredicateAccount, AccountKey(kp.GetAccountId()), "")); err != nil {
				return err
			}
		}
	}

	// Project each BlockStore and link it to its owning Account.
	for _, bs := range snap.BlockStores {
		if bs == nil || bs.GetBlockStoreId() == "" {
			continue
		}
		key := BlockStoreKey(bs.GetBlockStoreId())
		if err := upsertTypedObject(ctx, ws, key, BlockStoreTypeID, bs); err != nil {
			return err
		}
		if bs.GetOwnerAccountId() != "" {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, PredicateOwner, AccountKey(bs.GetOwnerAccountId()), "")); err != nil {
				return err
			}
		}
	}

	// Project each SharedObject and link it to its owning Account and BlockStore.
	for _, so := range snap.SharedObjects {
		if so == nil || so.GetObjectId() == "" {
			continue
		}
		key := SharedObjectKey(so.GetObjectId())
		if err := upsertTypedObject(ctx, ws, key, SharedObjectTypeID, so); err != nil {
			return err
		}
		if so.GetOwnerAccountId() != "" {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, PredicateOwner, AccountKey(so.GetOwnerAccountId()), "")); err != nil {
				return err
			}
		}
		if so.GetBlockStoreId() != "" {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, PredicateBlockStore, BlockStoreKey(so.GetBlockStoreId()), "")); err != nil {
				return err
			}
		}
	}
	return nil
}

// QueryAccountSpaces returns the sorted SharedObject keys owned by accountID
// via the provider/owner graph index.
func QueryAccountSpaces(ctx context.Context, ws world.WorldState, accountID string) ([]string, error) {
	// Look up all inbound owner quads for accountID.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", PredicateOwner, AccountKey(accountID), ""), 0)
	if err != nil {
		return nil, err
	}

	// Filter to Space subjects and return them sorted and deduplicated.
	out := make([]string, 0, len(quads))
	for _, q := range quads {
		subj := strings.Trim(q.GetSubject(), "<>")
		if strings.HasPrefix(subj, "spaces/") {
			out = append(out, subj)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// QueryAccountSessions returns the sorted Session keys bound to accountID via
// the provider/account graph index.
func QueryAccountSessions(ctx context.Context, ws world.WorldState, accountID string) ([]string, error) {
	// Look up all inbound account quads for accountID.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", PredicateAccount, AccountKey(accountID), ""), 0)
	if err != nil {
		return nil, err
	}

	// Filter to Session subjects and return them sorted and deduplicated.
	out := make([]string, 0, len(quads))
	for _, q := range quads {
		subj := strings.Trim(q.GetSubject(), "<>")
		if strings.HasPrefix(subj, "sessions/") {
			out = append(out, subj)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// upsertTypedObject writes a protobuf message to key and registers its TypeID.
func upsertTypedObject(ctx context.Context, ws world.WorldState, key, typeID string, msg any) error {
	// Check whether the object already exists before creating or updating it.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil {
		world.ReleaseObjectState(obj)
		return err
	}
	if !found {
		world.ReleaseObjectState(obj)
		created, _, err := world.CreateWorldObject(ctx, ws, key, func(cursor *block.Cursor) error {
			cursor.SetBlock(msg, true)
			return nil
		})
		world.ReleaseObjectState(created)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, key, typeID)
	}
	defer world.ReleaseObjectState(obj)
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(msg, true)
		return nil
	})
	return err
}
