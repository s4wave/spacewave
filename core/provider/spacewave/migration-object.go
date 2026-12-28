package provider_spacewave

import (
	"bytes"
	"context"
	"net/http"
	"path"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	provider_migration "github.com/s4wave/spacewave/core/provider/migration"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
)

// ErrMigrationTargetExists is returned by ImportMigrationObject when the cloud
// refuses to create the migrated object because it already holds it under
// another config, as when the source's config changed after an interrupted
// import. The cloud's copy then lacks that change, so the import fails and the
// Session stays on the source. A repeat under an unchanged config is complete:
// the cloud keeps its state, then takes the checkpoint and operations posted
// after the copy.
var ErrMigrationTargetExists = errors.New("cloud already holds the migrated object")

// SpaceBus returns the bus this account's Spaces resolve their operation
// types on.
func (a *ProviderAccount) SpaceBus() bus.Bus {
	return a.p.b
}

// ImportMigrationObject preserves the resource ID, signed history, and accepted
// state. Cloud resources retain their existing store. Local resources are copied
// and flushed to the provider before account authority may move.
func (a *ProviderAccount) ImportMigrationObject(
	ctx context.Context,
	source provider_migration.Account,
	object sobject.SharedObject,
	entry *sobject.SharedObjectListEntry,
	state *sobject.SOState,
) error {
	// Within one cloud, the resource only changes accounts.
	client, _, _, err := a.getReadySessionClient(ctx)
	if err != nil {
		return err
	}
	id := object.GetSharedObjectID()
	if cloud, ok := source.(*ProviderAccount); ok && cloud.p.endpoint == a.p.endpoint {
		// Publish the source's pending blocks and checkpoint while its current
		// Session still has authority to finish the upload.
		if err := object.GetBlockStore().(*BlockStore).ForceSync(ctx); err != nil {
			return errors.Wrap(err, "flush resource before account transfer")
		}
		_, err := client.TransferResource(ctx, id, "account", a.accountID)
		if err == nil {
			a.BumpLocalEpoch()
		}
		return err
	}

	// Read the signed config history and wait until local writes are durable.
	history, ok := object.(interface {
		ReadSharedObjectFullConfigHistory(context.Context, *sobject.SharedObjectConfig) ([]*sobject.SOConfigChange, error)
	})
	if !ok {
		return errors.New("source cannot supply this Space's signed history")
	}
	changes, err := history.ReadSharedObjectFullConfigHistory(ctx, state.GetConfig())
	if err != nil {
		return err
	}
	if durable, ok := object.(interface{ WaitDurable(context.Context) error }); ok {
		if err := durable.WaitDurable(ctx); err != nil {
			return err
		}
	}

	// List the World and payloads a Space's state reads to preserve that
	// state.
	var roots []*block.BlockRef
	space := entry.GetMeta().GetBodyType() == "space"
	if space {
		roots, err = provider_migration.Roots(ctx, a.le, source.SpaceBus(), a.p.sfs, object, entry.GetRef(), state)
		if err != nil {
			return err
		}
	}

	// Encode the checkpoint and the history.
	last, err := changes[len(changes)-1].MarshalVT()
	if err != nil {
		return err
	}
	checkpoint, err := (&api.PostCheckpointRequest{Checkpoint: state.GetCheckpoint()}).MarshalVT()
	if err != nil {
		return err
	}
	chain, err := (&sobject.SOConfigChainResponse{ConfigChanges: changes, KeyEpochs: state.GetKeyEpochs()}).MarshalVT()
	if err != nil {
		return err
	}

	// Create the resource with its state. The recovery envelopes seal to the
	// keypairs the cloud lists on each attempt, so a stale rejection retries
	// with no refresh.
	create := func(ctx context.Context) error {
		return a.createMigrationObject(ctx, client, object, entry, state, last, checkpoint, chain)
	}
	if err := retryStaleRecovery(ctx, a.le, func(context.Context) error { return nil }, create); err != nil {
		return err
	}

	// Copy the World and payloads of a Space.
	if space {
		if err := a.copyMigrationSpace(ctx, client, id, object.GetBlockStore(), roots, state.GetCheckpoint()); err != nil {
			return err
		}
	}

	// Post the operations the checkpoint does not cover.
	for ops := range slices.Chunk(state.GetOps(), 50) {
		if err := client.PostOps(ctx, id, ops); err != nil {
			return err
		}
	}
	a.BumpLocalEpoch()
	return nil
}

// createMigrationObject posts one create-with-state of a migrated object. The
// config change carries the key epoch, invites, and recovery envelopes sealed
// to the destination account's keypairs, which this reads from the cloud. A 409
// that is not stale recovery envelopes means the cloud holds the object.
func (a *ProviderAccount) createMigrationObject(
	ctx context.Context,
	client *SessionClient,
	object sobject.SharedObject,
	entry *sobject.SharedObjectListEntry,
	state *sobject.SOState,
	last, checkpoint, chain []byte,
) error {
	// Encode the latest config change with its key epoch, invites, and
	// recovery envelopes.
	envelopes, err := a.migrationRecoveryEnvelopes(ctx, client, object, state)
	if err != nil {
		return err
	}
	configReq := &api.PostConfigStateRequest{
		ConfigChange:      last,
		Invites:           state.GetInvites(),
		RecoveryEnvelopes: envelopes,
	}
	if epoch := state.CurrentKeyEpoch(); epoch != nil {
		configReq.KeyEpochPresence = &api.PostConfigStateRequest_KeyEpoch{KeyEpoch: epoch}
	}
	config, err := configReq.MarshalVT()
	if err != nil {
		return err
	}

	// Name the resource and build its create request with the history.
	meta := entry.GetMeta()
	request, err := buildCreateWithStateRequest(CreateDisplayName(meta), meta.GetBodyType(), "account", a.accountID, meta.GetAccountPrivate(), config, checkpoint)
	if err != nil {
		return err
	}
	request.ConfigHistory = chain
	body, err := request.MarshalVT()
	if err != nil {
		return err
	}

	// Create the resource, reporting a 409 other than stale recovery envelopes
	// as a target the cloud already holds.
	_, err = client.doPostBinary(ctx, path.Join("/api/sobject", object.GetSharedObjectID(), "create-with-state"), body, nil, SeedReasonMutation)
	if err != nil && !clouderror.IsStaleRecoveryEnvelopes(err) {
		var ce *cloudError
		if errors.As(err, &ce) && ce.StatusCode == http.StatusConflict {
			return errors.Wrap(ErrMigrationTargetExists, err.Error())
		}
	}
	return err
}

// copyMigrationSpace copies the blocks under roots from src into the cloud
// store of resource id, flushes the store, then posts checkpoint again. The
// cloud takes the checkpoint as a repeat once the copy is durable. The
// create-with-state post before the copy already made checkpoint the cloud's
// state, since a push needs the store the create makes. A flush that holds a
// corrupt block back fails the import, and until a repeat import finishes the
// copy the cloud serves that checkpoint over blocks it lacks.
func (a *ProviderAccount) copyMigrationSpace(
	ctx context.Context,
	client *SessionClient,
	id string,
	src block.StoreOps,
	roots []*block.BlockRef,
	checkpoint *sobject.SOCheckpoint,
) error {
	// Mount the destination store.
	store, release, err := a.MountBlockStore(ctx, NewBlockStoreRef(a.GetProviderID(), a.accountID, id), nil)
	if err != nil {
		return err
	}
	defer release()

	// Copy under a stage in the local cache bucket, which holds the copy until
	// the flush has uploaded it. The cloud's packs hold it from then on. The
	// stage is nil on a cache that holds no roots and frees nothing.
	stage, err := provider_migration.CopyRoots(ctx, src, roots, store, nil)
	if err != nil {
		return err
	}
	if stage != nil {
		defer stage.Release()
		if err := stage.CheckHeld(ctx, roots...); err != nil {
			return err
		}
	}
	if err := store.(*BlockStore).ForceSync(ctx); err != nil {
		return err
	}
	return client.PostCheckpoint(ctx, id, checkpoint)
}

// migrationRecoveryEnvelopes gives the destination entity its ordinary recovery
// capability. Unknown external entity keys remain an explicit import blocker.
func (a *ProviderAccount) migrationRecoveryEnvelopes(
	ctx context.Context,
	client *SessionClient,
	object sobject.SharedObject,
	state *sobject.SOState) ([]*sobject.SOEntityRecoveryEnvelope,
	error,
) {
	// Only this account's entity may read the Space.
	roles := listReadableEntityRoles(state.GetConfig())
	if len(roles) == 0 {
		return nil, nil
	}
	if len(roles) != 1 || roles[a.accountID] == sobject.SOParticipantRole_SOParticipantRole_UNKNOWN {
		return nil, errors.New("this Space's external account recovery keys must be available before cloud import")
	}

	// Load the destination account's recovery public keys.
	info, err := client.GetAccountState(ctx)
	if err != nil {
		return nil, err
	}
	public, err := pubKeysFromEntityKeypairs(info.GetKeypairs())
	if err != nil {
		return nil, err
	}
	if len(public) == 0 {
		return nil, errors.New("destination account has no recovery key")
	}

	// Seal the local grant into a recovery envelope for the account.
	host := object.(sobject.InviteHost)
	epoch := state.CurrentKeyEpoch()
	for _, grant := range epoch.GetGrants() {
		if grant.GetPeerId() != object.GetPeerID().String() {
			continue
		}
		inner, err := grant.DecryptInnerData(host.GetPrivKey(), object.GetSharedObjectID())
		if err != nil {
			return nil, err
		}
		envelope, err := sobject.BuildSOEntityRecoveryEnvelope(
			a.accountID, epoch.GetEpoch(), state.GetConfig(),
			&sobject.SOEntityRecoveryMaterial{EntityId: a.accountID, Role: roles[a.accountID], GrantInner: inner},
			public,
		)
		if err != nil {
			return nil, err
		}
		return []*sobject.SOEntityRecoveryEnvelope{envelope}, nil
	}
	return nil, errors.New("source has no readable grant for this Space")
}

// ReadSharedObjectFullConfigHistory returns the provider's verified immutable chain.
func (s *SharedObject) ReadSharedObjectFullConfigHistory(ctx context.Context, target *sobject.SharedObjectConfig) ([]*sobject.SOConfigChange, error) {
	// Fetch the provider's chain.
	// Resolve the current signer before the cloud request.
	cli, err := s.tkr.a.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Fetch and decode the complete cloud config chain.
	data, err := cli.GetConfigChain(ctx, s.GetSharedObjectID())
	if err != nil {
		return nil, err
	}
	chain := &sobject.SOConfigChainResponse{}
	if err := chain.UnmarshalVT(data); err != nil {
		return nil, err
	}

	// Trim it to the target and verify it from genesis.
	changes := chain.GetConfigChanges()
	for len(changes) > 0 && changes[len(changes)-1].GetConfigSeqno() > target.GetConfigChainSeqno() {
		changes = changes[:len(changes)-1]
	}
	if err := sobject.VerifyConfigChain(s.GetSharedObjectID(), changes); err != nil {
		return nil, err
	}

	// The last entry must be the accepted configuration.
	last := changes[len(changes)-1]
	hash, err := sobject.HashSOConfigChange(last)
	if err != nil {
		return nil, err
	}
	if last.GetConfigSeqno() != target.GetConfigChainSeqno() || !bytes.Equal(hash, target.GetConfigChainHash()) {
		return nil, errors.New("provider history does not reach the accepted configuration")
	}
	return changes, nil
}

// ReadSharedObjectConfigHistory exposes the same lineage to a local destination.
func (s *SharedObject) ReadSharedObjectConfigHistory(
	ctx context.Context,
	target *sobject.SharedObjectConfig) (*sobject.SharedObjectConfig,
	[]*sobject.SOConfigChange,
	error,
) {
	// Read the full lineage up to target.
	changes, err := s.ReadSharedObjectFullConfigHistory(ctx, target)
	if err != nil {
		return nil, nil, err
	}
	base := changes[0].GetConfig().CloneVT()
	base.ConfigChainSeqno = 0
	base.ConfigChainHash, err = sobject.HashSOConfigChange(changes[0])
	return base, changes[1:], err
}

// ReadSharedObjectGenesis preserves the original bootstrap when moving locally.
func (s *SharedObject) ReadSharedObjectGenesis(ctx context.Context, base *sobject.SharedObjectConfig) (*sobject.SOConfigChange, error) {
	changes, err := s.ReadSharedObjectFullConfigHistory(ctx, base)
	if err != nil {
		return nil, err
	}
	return changes[0], nil
}
