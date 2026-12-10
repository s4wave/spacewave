package provider_local

import (
	"bytes"
	"context"
	"sync"
	"time"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/sobject"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/peer"
)

// rendezvousRecord pairs a mounted SharedObject's rendezvous entry with the
// mount instance that registered it, so an older mount exiting after a reload
// never removes its successor's entry.
type rendezvousRecord struct {
	// owner is the mounted SharedObject that registered entry.
	owner *SharedObject
	// entry is the scope source fed to rendezvous.Set.
	entry rendezvous.Entry
}

// rendezvousRegistry tracks the live rendezvous scope sources for mounted
// SharedObjects and publishes atomic token snapshots into its rendezvous.Set.
type rendezvousRegistry struct {
	// set is the lock-free atomic rendezvous token table read by discovery.
	set *rendezvous.Set

	// mtx guards entries and serializes snapshots published into set.
	mtx sync.Mutex
	// entries maps each mounted SharedObject ID to its active scope record.
	entries map[string]rendezvousRecord
}

// newRendezvousRegistry constructs an empty rendezvous registry.
func newRendezvousRegistry() *rendezvousRegistry {
	return &rendezvousRegistry{
		set:     rendezvous.NewSet(),
		entries: make(map[string]rendezvousRecord),
	}
}

// Set returns the live lock-free rendezvous token table.
func (r *rendezvousRegistry) Set() *rendezvous.Set {
	return r.set
}

// Upsert records or replaces the scope source for soID and rebuilds the
// atomic token table.
func (r *rendezvousRegistry) Upsert(soID string, owner *SharedObject, scope rendezvous.Scope, key []byte) {
	// Update the source map and publish a fresh immutable snapshot under mtx.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.entries[soID] = rendezvousRecord{
		owner: owner,
		entry: rendezvous.Entry{
			Scope: scope,
			ID:    soID,
			Key:   bytes.Clone(key),
		},
	}
	r.rebuildLocked()
}

// Remove deletes the scope source for soID when owned by owner and rebuilds
// the atomic token table.
func (r *rendezvousRegistry) Remove(soID string, owner *SharedObject) {
	// Remove only the matching mount's record so a reload never drops its successor.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	rec, ok := r.entries[soID]
	if !ok || (owner != nil && rec.owner != owner) {
		return
	}
	delete(r.entries, soID)
	r.rebuildLocked()
}

// rebuildLocked snapshots all live entries and swaps them into r.set.
// Caller holds r.mtx.
func (r *rendezvousRegistry) rebuildLocked() {
	entries := make([]rendezvous.Entry, 0, len(r.entries))
	for _, rec := range r.entries {
		entries = append(entries, rec.entry)
	}
	r.set.Rebuild(time.Now(), entries)
}

// GetRendezvousSet returns the account's live rotating-HMAC rendezvous token
// set, updated on Space and Account settings mount, unmount, and SOKeyEpoch
// rotation.
func (a *ProviderAccount) GetRendezvousSet() *rendezvous.Set {
	return a.rendezvous.Set()
}

// rendezvousScopeForSO classifies soID as ScopeAccount when it is an account
// settings SharedObject, or ScopeSpace otherwise.
func (a *ProviderAccount) rendezvousScopeForSO(soID string) rendezvous.Scope {
	for _, entry := range a.soListCtr.GetValue().GetSharedObjects() {
		if entry.GetRef().GetProviderResourceRef().GetId() != soID {
			continue
		}
		if entry.GetMeta().GetBodyType() == account_settings.BodyType {
			return rendezvous.ScopeAccount
		}
		return rendezvous.ScopeSpace
	}
	return rendezvous.ScopeSpace
}

// applyRendezvousState extracts the current SOKeyEpoch encryption key from
// state and updates the account's rendezvous token set, removing the entry
// when the local peer has no readable grant.
func (a *ProviderAccount) applyRendezvousState(soID string, so *SharedObject, state *sobject.SOState) (uint64, bool) {
	// Extract the local peer's current epoch encryption key from state.
	key, epoch, ok := extractRendezvousKey(soID, so.localPid, so.localPriv, state)
	if !ok {
		a.rendezvous.Remove(soID, so)
		return epoch, false
	}

	// Publish the updated scope entry into the atomic rendezvous table.
	a.rendezvous.Upsert(soID, so, a.rendezvousScopeForSO(soID), key)
	return epoch, true
}

// watchMountedRendezvous watches so's SOState for SOKeyEpoch rotations and
// updates the account's rendezvous token set until ctx ends.
func (a *ProviderAccount) watchMountedRendezvous(ctx context.Context, soID string, so *SharedObject, lastEpoch uint64, hadKey bool) {
	// Follow the mounted host's state container for epoch changes.
	states, release, err := so.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		return
	}
	defer release()
	state := states.GetValue()

	// Re-extract the rendezvous key only when the current key epoch or local
	// grant presence changes, skipping ordinary op commits.
	for {
		next, err := states.WaitValueChange(ctx, state, nil)
		if err != nil {
			return
		}
		state = next
		current := next.CurrentKeyEpoch()
		nextEpoch := uint64(0)
		hasGrant := false
		if current != nil {
			nextEpoch = current.GetEpoch()
			hasGrant = current.FindGrant(so.localPid.String()) != nil
		}
		if nextEpoch == lastEpoch && hasGrant == hadKey {
			continue
		}
		lastEpoch, hadKey = a.applyRendezvousState(soID, so, next)
	}
}

// extractRendezvousKey decrypts the local peer's grant in state's current
// SOKeyEpoch and returns the raw block-encryption symmetric key, epoch number,
// and whether a usable key was found.
func extractRendezvousKey(soID string, localPid peer.ID, localPriv crypto.PrivKey, state *sobject.SOState) ([]byte, uint64, bool) {
	// Locate the local peer's grant in the latest key epoch.
	current := state.CurrentKeyEpoch()
	if current == nil {
		return nil, 0, false
	}
	epoch := current.GetEpoch()
	grant := current.FindGrant(localPid.String())
	if grant == nil {
		return nil, epoch, false
	}

	// Decrypt the grant to obtain the epoch's block-transform steps.
	inner, err := grant.DecryptInnerData(localPriv, soID)
	if err != nil {
		return nil, epoch, false
	}

	// Extract the symmetric key from the block-encryption transform step.
	for _, step := range inner.GetTransformConf().GetSteps() {
		if step.GetId() != transform_blockenc.ConfigID {
			continue
		}
		data := step.GetConfig()
		if len(data) == 0 {
			continue
		}
		conf := &transform_blockenc.Config{}
		if data[0] == '{' {
			if err := conf.UnmarshalJSON(data); err != nil {
				continue
			}
		}
		if data[0] != '{' {
			if err := conf.UnmarshalVT(data); err != nil {
				continue
			}
		}
		if key := conf.GetKey(); len(key) >= 16 {
			return bytes.Clone(key), epoch, true
		}
	}
	return nil, epoch, false
}
