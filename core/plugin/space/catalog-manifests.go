package plugin_space

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/sobject"
	space "github.com/s4wave/spacewave/core/space"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// catalogSpaceWatcher holds one background ManifestTypeID-indexed watcher on
// one approved catalog Space Engine so non-manifest commits in the catalog
// Space never wake this Space's plugin loader.
type catalogSpaceWatcher struct {
	// engine is the catalog World Engine being watched.
	engine world.Engine
	// cancel stops the background watcher goroutine.
	cancel context.CancelFunc
	// done closes when the background watcher goroutine exits.
	done chan struct{}
}

// catalogManifestResolver resolves SpacePluginInstallation.catalog_refs from
// DevicePolicy-approved catalog Spaces and maintains ManifestTypeID-indexed
// WatchIndexedChanges subscriptions for follow_latest channels.
type catalogManifestResolver struct {
	// ctx is the Space watch-loop lifecycle context.
	ctx context.Context
	// b is the parent bus where PolicyStore and catalog Space Engines live.
	b bus.Bus
	// le logs catalog resolution warnings.
	le *logrus.Entry
	// wake wakes the Space plugin watch loop when policy or catalog manifests change.
	wake func()

	// policyMtx guards policy and policyCancel/policyDone.
	policyMtx sync.Mutex
	// policy holds the latest DevicePolicy snapshot.
	policy *device_policy.DevicePolicy
	// policyCancel stops the background PolicyStore.WaitChange watcher.
	policyCancel context.CancelFunc
	// policyDone closes when the policy watcher exits.
	policyDone chan struct{}

	// watchers maps catalogEngineID -> active ManifestTypeID watcher.
	// Owned exclusively by the watch-loop goroutine.
	watchers map[string]*catalogSpaceWatcher
	// wakeCount counts manifest-change wakes for tests and diagnostics.
	wakeCount atomic.Int64
}

// newCatalogManifestResolver constructs a catalog manifest resolver and starts
// watching DevicePolicy changes via PolicyStore.WaitChange.
func newCatalogManifestResolver(
	ctx context.Context,
	b bus.Bus,
	le *logrus.Entry,
	injectedStore *device_policy.PolicyStore,
	wake func(),
) *catalogManifestResolver {
	// Initialize state and start the reactive PolicyStore watcher goroutine.
	pCtx, pCancel := context.WithCancel(ctx)
	r := &catalogManifestResolver{
		ctx:          ctx,
		b:            b,
		le:           le,
		wake:         wake,
		policyCancel: pCancel,
		policyDone:   make(chan struct{}),
		watchers:     make(map[string]*catalogSpaceWatcher),
	}
	if injectedStore != nil {
		r.policy = injectedStore.Snapshot()
	}
	go r.watchPolicy(pCtx, injectedStore)
	return r
}

// watchPolicy follows PolicyStore.WaitChange without polling and wakes the
// Space plugin watch loop whenever DevicePolicy.plugin_catalog_space changes.
func (r *catalogManifestResolver) watchPolicy(ctx context.Context, store *device_policy.PolicyStore) {
	// Signal completion when the policy watcher exits.
	defer close(r.policyDone)

	// Look up PolicyStore on bus b when not injected directly.
	if store == nil && r.b != nil {
		lookedUp, ref, err := device_policy.ExLookupPolicyStore(ctx, r.b, false)
		if err != nil {
			return
		}
		if ref != nil {
			defer ref.Release()
		}
		store = lookedUp
	}
	if store == nil {
		return
	}

	// Watch PolicyStore snapshots and wake reconcilePlugins on every revision.
	last := r.currentPolicy()
	for {
		next, err := store.WaitChange(ctx, last)
		if err != nil {
			return
		}
		last = next
		r.policyMtx.Lock()
		r.policy = next
		r.policyMtx.Unlock()
		if r.wake != nil {
			r.wake()
		}
	}
}

// currentPolicy returns the latest DevicePolicy snapshot.
func (r *catalogManifestResolver) currentPolicy() *device_policy.DevicePolicy {
	r.policyMtx.Lock()
	p := r.policy
	r.policyMtx.Unlock()
	return p
}

// release stops the policy watcher and every active catalog manifest watcher.
func (r *catalogManifestResolver) release() {
	// Stop the policy watcher and wait for clean exit.
	r.policyCancel()
	<-r.policyDone

	// Stop all active catalog Space watchers and join them.
	for id, w := range r.watchers {
		w.cancel()
		<-w.done
		delete(r.watchers, id)
	}
}

// pruneWatchers stops catalog watchers for engines not in activeEngines.
func (r *catalogManifestResolver) pruneWatchers(activeEngines map[string]struct{}) {
	for id, w := range r.watchers {
		if _, keep := activeEngines[id]; !keep {
			w.cancel()
			<-w.done
			delete(r.watchers, id)
		}
	}
}

// resolveRefs resolves catalogRefs for pluginID from DevicePolicy-approved
// catalog Spaces and records which catalog Engine IDs need follow_latest
// watchers in activeFollowEngines.
func (r *catalogManifestResolver) resolveRefs(
	ctx context.Context,
	pluginID string,
	catalogRefs []*space_world.CatalogManifestRef,
	activeFollowEngines map[string]struct{},
) []*manifest.ManifestRef {
	// Return early when no catalog references or no policy exist.
	if len(catalogRefs) == 0 || r.b == nil {
		return nil
	}
	policy := r.currentPolicy()
	if policy == nil {
		return nil
	}

	// Resolve each catalog reference in order, skipping unapproved or unmounted catalogs.
	var out []*manifest.ManifestRef
	for _, ref := range catalogRefs {
		spaceID := ref.GetCatalogSpaceId()
		approved := device_policy.ApprovedPluginCatalogSpace(policy, spaceID)
		if approved == nil {
			r.le.WithFields(logrus.Fields{
				"plugin-id":     pluginID,
				"catalog-space": spaceID,
			}).Warn("refusing plugin catalog reference: catalog Space is not approved in DevicePolicy.plugin_catalog_space")
			continue
		}
		soRef := sobject.NewSharedObjectRef(
			approved.GetProviderId(),
			approved.GetAccountId(),
			approved.GetSpaceId(),
			approved.GetSpaceId(),
		)
		catalogEngineID := space.SpaceEngineId(soRef)
		resolved := r.resolveOneCatalogRef(ctx, pluginID, catalogEngineID, ref, activeFollowEngines)
		out = append(out, resolved...)
	}
	return out
}

// resolveOneCatalogRef resolves one approved CatalogManifestRef from catalogEngineID.
func (r *catalogManifestResolver) resolveOneCatalogRef(
	ctx context.Context,
	pluginID string,
	catalogEngineID string,
	ref *space_world.CatalogManifestRef,
	activeFollowEngines map[string]struct{},
) []*manifest.ManifestRef {
	// Look up the catalog Space World Engine without blocking if unmounted.
	catalogEngine, _, engRef, err := world.ExLookupWorldEngine(ctx, r.b, true, catalogEngineID, nil)
	if err != nil || catalogEngine == nil {
		if engRef != nil {
			engRef.Release()
		}
		r.le.WithFields(logrus.Fields{
			"plugin-id":     pluginID,
			"catalog-space": ref.GetCatalogSpaceId(),
		}).Debug("catalog Space is currently unmounted; falling back if local manifest_keys exist")
		return nil
	}
	defer engRef.Release()

	// Ensure a ManifestTypeID-indexed watcher is running when follow_latest is set.
	if ref.GetFollowLatest() {
		activeFollowEngines[catalogEngineID] = struct{}{}
		r.ensureFollowWatcher(ctx, catalogEngineID, catalogEngine)
		return r.readFollowLatest(ctx, catalogEngine, pluginID)
	}

	// Otherwise resolve the immutable pinned manifest key (and optional root ref).
	return r.readPinnedCatalogRef(ctx, catalogEngine, pluginID, ref)
}

// ensureFollowWatcher starts one ManifestTypeID-indexed watcher on
// catalogEngineID if one is not already running for this engine instance. The
// watch covers every commit after this call returns, so the caller reads the
// manifests afterwards.
func (r *catalogManifestResolver) ensureFollowWatcher(ctx context.Context, catalogEngineID string, catalogEngine world.Engine) {
	// Reuse a watcher of the same engine instance until its watch ends.
	if existing, ok := r.watchers[catalogEngineID]; ok {
		if existing.engine == catalogEngine {
			select {
			case <-existing.done:
			default:
				return
			}
		}
		existing.cancel()
		<-existing.done
		delete(r.watchers, catalogEngineID)
	}

	// Take the revision here and not in the goroutine, which could take it after
	// the caller's read and miss a manifest published in between.
	startSeq, err := catalogEngine.GetSeqno(ctx)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, r.le, err, "failed to watch catalog Space manifests")
		return
	}

	// Subscribe strictly to bldr/manifest <type> quads via WatchInterestedChanges.
	wCtx, wCancel := context.WithCancel(r.ctx)
	wDone := make(chan struct{})
	r.watchers[catalogEngineID] = &catalogSpaceWatcher{
		engine: catalogEngine,
		cancel: wCancel,
		done:   wDone,
	}
	go func() {
		defer wCancel()
		defer close(wDone)
		r.runManifestTypeWatch(wCtx, catalogEngine, startSeq)
	}()
}

// runManifestTypeWatch watches ONLY bldr/manifest <type> quads on catalogEngine
// after startSeq, so ordinary non-manifest commits in the catalog Space never
// wake this loader.
func (r *catalogManifestResolver) runManifestTypeWatch(ctx context.Context, catalogEngine world.Engine, startSeq uint64) {
	// Build the ManifestTypeID named interest.
	manifestTypePattern := world.NewGraphQuad(
		"",
		world_types.TypePred.String(),
		world_types.BuildTypeQuadValue(bldr_manifest_world.ManifestTypeID).String(),
		"",
	)
	interest, err := world.NewNamedInterest(nil, []world.GraphQuad{manifestTypePattern})
	if err != nil {
		return
	}

	// Wake the Space plugin watch loop only when a manifest object changes.
	_ = world.WatchInterestedChanges(ctx, catalogEngine, startSeq, interest, func(_ uint64, _ *world.ChangeSet) error {
		r.wakeCount.Add(1)
		if r.wake != nil {
			r.wake()
		}
		return nil
	})
}

// readFollowLatest reads the newest revision manifests per platform for
// pluginID from catalogEngine in one read transaction.
func (r *catalogManifestResolver) readFollowLatest(
	ctx context.Context,
	catalogEngine world.Engine,
	pluginID string,
) []*manifest.ManifestRef {
	// Open one read transaction on the catalog World.
	tx, err := catalogEngine.NewTransaction(ctx, false)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, r.le, err, "failed to open catalog Space read tx")
		return nil
	}
	defer tx.Discard()

	// Collect manifests from manifest stores, falling back to direct bldr/manifest objects.
	storeKeys, err := world_types.ListObjectsWithType(ctx, tx, bldr_manifest_world.ManifestStoreTypeID)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, r.le, err, "failed to list catalog manifest stores")
		return nil
	}
	var collected []*bldr_manifest_world.CollectedManifest
	if len(storeKeys) > 0 {
		var manifestErrs []error
		collected, manifestErrs, err = bldr_manifest_world.CollectManifestsForManifestID(ctx, tx, pluginID, nil, storeKeys...)
		if err != nil {
			warnOnErrorUnlessCanceled(ctx, r.le, err, "failed to collect catalog manifests")
			return nil
		}
		for _, merr := range manifestErrs {
			warnOnErrorUnlessCanceled(ctx, r.le, merr, "ignoring invalid catalog manifest")
		}
	}
	if len(collected) == 0 {
		manifestKeys, err := world_types.ListObjectsWithType(ctx, tx, bldr_manifest_world.ManifestTypeID)
		if err != nil {
			warnOnErrorUnlessCanceled(ctx, r.le, err, "failed to list direct catalog manifests")
			return nil
		}
		for _, mk := range manifestKeys {
			built, ref, lerr := bldr_manifest_world.LookupManifest(ctx, tx, mk)
			if lerr != nil || built.GetMeta().GetManifestId() != pluginID {
				continue
			}
			collected = append(collected, &bldr_manifest_world.CollectedManifest{
				Manifest:    built,
				ManifestRef: ref,
			})
		}
	}

	// Keep only the latest revision per platform and convert to cross-bus ManifestRefs.
	latest := bldr_manifest_world.FilterCollectedManifestsByLatestRev(collected)
	refs := make([]*manifest.ManifestRef, 0, len(latest))
	for _, m := range latest {
		ref, err := space_world.NewSpaceManifestRef(ctx, tx, m.Manifest.GetMeta(), m.ManifestRef)
		if err != nil {
			warnOnErrorUnlessCanceled(ctx, r.le, err, "failed to build catalog ManifestRef")
			continue
		}
		refs = append(refs, ref)
	}
	return refs
}

// readPinnedCatalogRef resolves an immutable pinned manifest_key (and optional
// base58 manifest_ref hash) from catalogEngine in one read transaction.
func (r *catalogManifestResolver) readPinnedCatalogRef(
	ctx context.Context,
	catalogEngine world.Engine,
	pluginID string,
	ref *space_world.CatalogManifestRef,
) []*manifest.ManifestRef {
	// Require a non-empty manifest_key for pinned catalog references.
	manifestKey := ref.GetManifestKey()
	if manifestKey == "" {
		return nil
	}
	tx, err := catalogEngine.NewTransaction(ctx, false)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, r.le, err, "failed to open catalog Space read tx for pin")
		return nil
	}
	defer tx.Discard()

	// Resolve the immutable manifest and verify optional pinned manifest_ref hash.
	resolved, err := space_world.LookupSpacePluginManifest(ctx, tx, pluginID, manifestKey)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, r.le, err, "failed to resolve pinned catalog manifest")
		return nil
	}
	if wantRoot := ref.GetManifestRef(); wantRoot != "" {
		gotRoot := resolved.GetManifestRef().GetRootRef().GetHash().MarshalString()
		if gotRoot != wantRoot {
			r.le.WithFields(logrus.Fields{
				"plugin-id": pluginID,
				"want-root": wantRoot,
				"got-root":  gotRoot,
			}).Warn("refusing pinned catalog manifest: root hash mismatch")
			return nil
		}
	}
	return []*manifest.ManifestRef{resolved}
}
