package resource_world

import (
	"context"
	"errors"
	"slices"
	"strings"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
)

// readScopePageLimit bounds internal type-index paging passes.
const readScopePageLimit uint32 = 512

// worldReadScope compiles a grant's WorldReadScope list for O(1) type lookup
// and prefix checking without scanning unrelated types.
type worldReadScope struct {
	// byType maps an allowed type_id to its permitted key prefixes.
	// An empty prefix entry means every key of that type is allowed.
	byType map[string][]string
	// allowedTypes holds all distinct allowed type IDs in sorted order.
	allowedTypes []string
	// hasUnprefixed is true when at least one scope allows any key prefix.
	hasUnprefixed bool
	// allPrefixes holds distinct key prefixes when hasUnprefixed is false.
	allPrefixes []string
}

// compileWorldReadScope compiles policy WorldReadScope entries into a lookup table.
func compileWorldReadScope(scopes []*device_policy.WorldReadScope) *worldReadScope {
	// Collect allowed prefixes per type_id using a set to avoid linear scans.
	compiled := &worldReadScope{
		byType: make(map[string][]string, len(scopes)),
	}
	seenByType := make(map[string]map[string]struct{}, len(scopes))
	prefixSet := make(map[string]struct{})
	for _, sc := range scopes {
		typeID := sc.GetTypeId()
		if typeID == "" {
			continue
		}
		prefix := sc.GetKeyPrefix()
		if prefix == "" {
			compiled.hasUnprefixed = true
			compiled.byType[typeID] = []string{""}
			continue
		}
		if existing := compiled.byType[typeID]; len(existing) == 1 && existing[0] == "" {
			continue
		}
		seen := seenByType[typeID]
		if seen == nil {
			seen = make(map[string]struct{})
			seenByType[typeID] = seen
		}
		if _, dup := seen[prefix]; !dup {
			seen[prefix] = struct{}{}
			compiled.byType[typeID] = append(compiled.byType[typeID], prefix)
		}
		prefixSet[prefix] = struct{}{}
	}

	// Sort allowed types and prefixes for deterministic iteration.
	compiled.allowedTypes = make([]string, 0, len(compiled.byType))
	for typeID := range compiled.byType {
		compiled.allowedTypes = append(compiled.allowedTypes, typeID)
	}
	slices.Sort(compiled.allowedTypes)
	if !compiled.hasUnprefixed {
		compiled.allPrefixes = make([]string, 0, len(prefixSet))
		for p := range prefixSet {
			compiled.allPrefixes = append(compiled.allPrefixes, p)
		}
		slices.Sort(compiled.allPrefixes)
	}
	return compiled
}

// allowsType reports whether typeID is included in the compiled scope.
func (s *worldReadScope) allowsType(typeID string) bool {
	if s == nil || typeID == "" {
		return false
	}
	_, ok := s.byType[typeID]
	return ok
}

// types returns the sorted slice of allowed type IDs.
func (s *worldReadScope) types() []string {
	if s == nil {
		return nil
	}
	return s.allowedTypes
}

// allowsKeyOfType reports whether an object of typeID at key is permitted.
func (s *worldReadScope) allowsKeyOfType(typeID, key string) bool {
	// Reject empty inputs or types outside the grant.
	if s == nil || typeID == "" || key == "" {
		return false
	}
	prefixes, ok := s.byType[typeID]
	if !ok {
		return false
	}
	for _, p := range prefixes {
		if p == "" || strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// hasTypePrefixNarrowing reports whether typeID has key_prefix restrictions.
func (s *worldReadScope) hasTypePrefixNarrowing(typeID string) bool {
	prefixes, ok := s.byType[typeID]
	if !ok {
		return true
	}
	return !slices.Contains(prefixes, "")
}

// couldAllowKey reports whether key matches at least one scope's key_prefix.
func (s *worldReadScope) couldAllowKey(key string) bool {
	if s == nil || len(s.allowedTypes) == 0 || key == "" {
		return false
	}
	if s.hasUnprefixed {
		return true
	}
	for _, p := range s.allPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// unbridgedScopeErr builds a structured cross-space/unbridged error.
func unbridgedScopeErr(detail string) error {
	return s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeUnbridged, detail)
}

// leaseCauseErr returns the structured bridge error that ended leaseCtx.
func leaseCauseErr(leaseCtx context.Context) error {
	if cause := context.Cause(leaseCtx); cause != nil {
		if s4wave_space_bridge.ErrorCode(cause) != "" {
			return cause
		}
		return s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeRevoked, cause.Error())
	}
	return s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeRevoked, "cross-space world view lease ended")
}

// checkLeaseCtx checks whether leaseCtx or caller ctx has already ended.
func checkLeaseCtx(ctx, leaseCtx context.Context) error {
	if leaseCtx != nil && leaseCtx.Err() != nil {
		return leaseCauseErr(leaseCtx)
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

// withLeaseCtx returns a child context that cancels when either ctx or leaseCtx ends.
func withLeaseCtx(ctx, leaseCtx context.Context) (context.Context, func()) {
	// Return caller ctx directly when no lease context is bound.
	if leaseCtx == nil {
		return ctx, func() {}
	}
	derived, cancel := context.WithCancelCause(ctx)
	if leaseCtx.Err() != nil {
		cancel(leaseCauseErr(leaseCtx))
		return derived, func() { cancel(nil) }
	}
	stop := context.AfterFunc(leaseCtx, func() {
		cancel(leaseCauseErr(leaseCtx))
	})
	return derived, func() {
		stop()
		cancel(nil)
	}
}

// NewReadScopedEngine wraps engine in a read-only World Engine enforcing scopes
// and bound to leaseCtx. Every write, raw block cursor, and out-of-scope read
// is refused with cross-space/unbridged. When leaseCtx cancels, active watches
// and subsequent reads return the lease cancellation cause immediately.
func NewReadScopedEngine(
	leaseCtx context.Context,
	engine world.Engine,
	scopes []*device_policy.WorldReadScope,
) world.Engine {
	return &scopedReadEngine{
		leaseCtx: leaseCtx,
		engine:   engine,
		scope:    compileWorldReadScope(scopes),
	}
}

// scopedReadEngine implements world.Engine and world.IndexedChangeWatcher
// without embedding, so any interface addition must be scoped explicitly.
type scopedReadEngine struct {
	// leaseCtx ends when the cross-Space lease is revoked, unmounted, or denied.
	leaseCtx context.Context
	// engine is the target Space's World Engine.
	engine world.Engine
	// scope holds the compiled WorldReadScope allow-list.
	scope *worldReadScope
}

// OperationAuthor forwards the target engine's author metadata after checking the lease.
func (e *scopedReadEngine) OperationAuthor(ctx context.Context) (peer.ID, string, error) {
	// Refuse an ended lease.
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return "", "", err
	}

	// Wait for the target engine no longer than the lease.
	waitCtx, stop := withLeaseCtx(ctx, e.leaseCtx)
	defer stop()
	device, person, err := e.engine.OperationAuthor(waitCtx)
	if err != nil && e.leaseCtx != nil && e.leaseCtx.Err() != nil {
		return "", "", leaseCauseErr(e.leaseCtx)
	}
	return device, person, err
}

// NewTransaction refuses write transactions and returns a read-scoped read transaction.
func (e *scopedReadEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	// Check lease status and refuse write transactions.
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return nil, err
	}
	if write {
		return nil, unbridgedScopeErr("cross-space world view is read-only")
	}

	// Open a read-only transaction on the target engine and wrap it. The open
	// waits for the engine no longer than the lease, and the transaction keeps
	// the lease context until Discard.
	txCtx, stop := withLeaseCtx(ctx, e.leaseCtx)
	tx, err := e.engine.NewTransaction(txCtx, false)
	if err != nil {
		stop()
		if e.leaseCtx != nil && e.leaseCtx.Err() != nil {
			return nil, leaseCauseErr(e.leaseCtx)
		}
		return nil, err
	}
	return &scopedReadTx{
		scopedReadWorldState: scopedReadWorldState{
			leaseCtx: e.leaseCtx,
			base:     tx,
			scope:    e.scope,
		},
		tx:   tx,
		stop: stop,
	}, nil
}

// Sync refuses mutation durability fencing on a read-only cross-Space view.
func (e *scopedReadEngine) Sync(ctx context.Context) (bool, error) {
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return false, err
	}
	return false, unbridgedScopeErr("cross-space world view is read-only")
}

// SyncThrough refuses mutation durability fencing on a read-only cross-Space view.
func (e *scopedReadEngine) SyncThrough(ctx context.Context, _ uint64) (uint64, error) {
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return 0, err
	}
	return 0, unbridgedScopeErr("cross-space world view is read-only")
}

// BuildStorageCursor refuses raw target blockstore cursors to preserve type isolation.
func (e *scopedReadEngine) BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error) {
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return nil, err
	}
	return nil, unbridgedScopeErr("raw storage cursors are not permitted on a cross-space world view")
}

// AccessWorldState refuses raw target World root cursors to preserve type isolation.
func (e *scopedReadEngine) AccessWorldState(
	ctx context.Context,
	_ *bucket.ObjectRef,
	_ func(*bucket_lookup.Cursor) error,
) error {
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return err
	}
	return unbridgedScopeErr("raw world root access is not permitted on a cross-space world view")
}

// StageWorldState refuses write staging on a read-only cross-Space view.
func (e *scopedReadEngine) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return nil, err
	}
	return nil, unbridgedScopeErr("cross-space world view is read-only")
}

// GetSeqno returns the target engine's current sequence number.
func (e *scopedReadEngine) GetSeqno(ctx context.Context) (uint64, error) {
	// Refuse an ended lease.
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return 0, err
	}

	// Wait for the target engine no longer than the lease.
	waitCtx, stop := withLeaseCtx(ctx, e.leaseCtx)
	defer stop()
	seqno, err := e.engine.GetSeqno(waitCtx)
	if err != nil && e.leaseCtx != nil && e.leaseCtx.Err() != nil {
		return 0, leaseCauseErr(e.leaseCtx)
	}
	return seqno, err
}

// WaitSeqno waits for the target engine's sequence number while bound to leaseCtx.
func (e *scopedReadEngine) WaitSeqno(ctx context.Context, value uint64) (uint64, error) {
	// Wait under the combined lease context and report lease errors cleanly.
	waitCtx, stop := withLeaseCtx(ctx, e.leaseCtx)
	defer stop()
	seqno, err := e.engine.WaitSeqno(waitCtx, value)
	if err != nil && e.leaseCtx != nil && e.leaseCtx.Err() != nil {
		return 0, leaseCauseErr(e.leaseCtx)
	}
	return seqno, err
}

// WaitObjectRev verifies key is admitted by scope before waiting on its revision.
func (e *scopedReadEngine) WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	// Verify lease and scope admission before delegating.
	waitCtx, stop := withLeaseCtx(ctx, e.leaseCtx)
	defer stop()
	if err := e.verifyKeysEngine(waitCtx, []string{key}); err != nil {
		return 0, err
	}

	// Wait on the underlying object revision and map lease cancellation cleanly.
	nextRev, err := e.engine.WaitObjectRev(waitCtx, key, rev, ignoreNotFound)
	if err != nil && e.leaseCtx != nil && e.leaseCtx.Err() != nil {
		return 0, leaseCauseErr(e.leaseCtx)
	}
	return nextRev, err
}

// WatchChanges routes unfiltered watch requests through the type-indexed scoped watcher.
func (e *scopedReadEngine) WatchChanges(
	ctx context.Context,
	afterSeqno uint64,
	touches world.ChangeFilter,
	cb func(seqno uint64, changes *world.ChangeSet) error,
) error {
	var interest *world.ChangeInterest
	if touches != nil {
		interest = world.NewChangeInterest(touches)
	}
	return e.WatchIndexedChanges(ctx, afterSeqno, interest, cb)
}

// WatchIndexedChanges watches only admitted keys and allowed <type> quad edges
// via WatchInterestedChanges so unrelated target commits never wake this watcher
// and steady-state admitted body updates incur zero target tree reads.
func (e *scopedReadEngine) WatchIndexedChanges(
	ctx context.Context,
	afterSeqno uint64,
	callerInterest *world.ChangeInterest,
	cb func(seqno uint64, changes *world.ChangeSet) error,
) error {
	// Bind the watch lifetime to both caller ctx and leaseCtx.
	watchCtx, stop := withLeaseCtx(ctx, e.leaseCtx)
	defer stop()
	if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
		return err
	}

	// Seed the in-memory admitted-key map once from allowed types and capture
	// the seed seqno so no commit between seed and subscribe can be missed.
	admitted, seedSeqno, err := e.seedAdmittedKeys(watchCtx)
	if err != nil {
		if e.leaseCtx != nil && e.leaseCtx.Err() != nil {
			return leaseCauseErr(e.leaseCtx)
		}
		return err
	}
	typePatterns := buildAllowedTypePatterns(e.scope.types())

	// Keep one WatchSlot across admitted-key index updates so no commits drop.
	slot := new(world.WatchSlot)
	defer slot.Close()
	slottedBaseCtx := world.WithWatchSlot(watchCtx, slot)
	curAfter := afterSeqno

	// Refresh a caller ahead of the World, which was replaced below what the
	// caller read. Every later report is news to the caller.
	if seedSeqno < afterSeqno {
		unknown := world.NewUnknownChangeSet(world.UnknownReplacedWorld)
		if callerInterest.Accepts(unknown) {
			if err := cb(seedSeqno, unknown); err != nil {
				return err
			}
		}
		curAfter = seedSeqno
	}

	// Loop until caller cancellation or lease termination, re-indexing on type changes.
	for {
		// Check cancellation before subscribing.
		if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
			return err
		}

		// Build a named interest covering only admitted keys and allowed type quads.
		namedInterest, err := buildScopedChangeInterest(admitted, typePatterns)
		if err != nil {
			return err
		}
		if namedInterest == nil {
			// Empty scope: park until ctx or lease ends with zero target wakes.
			<-watchCtx.Done()
			if e.leaseCtx != nil && e.leaseCtx.Err() != nil {
				return leaseCauseErr(e.leaseCtx)
			}
			return ctx.Err()
		}

		// Subscribe until an admitted-key membership change requires re-indexing.
		innerCtx, innerCancel := context.WithCancel(slottedBaseCtx)
		restart := false
		err = world.WatchInterestedChanges(innerCtx, e.engine, curAfter, namedInterest, func(seqno uint64, changes *world.ChangeSet) error {
			// Check lease before handling or delivering any change.
			if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
				return err
			}

			// Handle unknown changes by refreshing admitted keys and forwarding Unknown.
			if changes.Unknown {
				refreshed, _, rerr := e.seedAdmittedKeys(watchCtx)
				if rerr != nil {
					return rerr
				}
				admitted = refreshed
				curAfter = seqno
				restart = true
				if callerInterest.Accepts(changes) {
					if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
						return err
					}
					if serr := cb(seqno, world.NewUnknownChangeSet(changes.Cause)); serr != nil {
						return serr
					}
				}
				innerCancel()
				return nil
			}

			// Re-verify key types ONLY when a <type> quad changed in this commit.
			filtered, changed, ferr := e.filterChangeSet(watchCtx, admitted, changes)
			if ferr != nil {
				return ferr
			}
			curAfter = seqno
			if filtered != nil && callerInterest.Accepts(filtered) {
				if err := checkLeaseCtx(ctx, e.leaseCtx); err != nil {
					return err
				}
				if serr := cb(seqno, filtered); serr != nil {
					return serr
				}
			}
			if changed {
				restart = true
				innerCancel()
			}
			return nil
		})
		innerCancel()

		// Return lease cause immediately when leaseCtx ended.
		if e.leaseCtx != nil && e.leaseCtx.Err() != nil {
			return leaseCauseErr(e.leaseCtx)
		}
		if restart && watchCtx.Err() == nil {
			continue
		}
		return err
	}
}

// seedAdmittedKeys loads all object keys currently matching scope and the
// snapshot seqno in one read transaction.
func (e *scopedReadEngine) seedAdmittedKeys(ctx context.Context) (map[string]string, uint64, error) {
	// Return empty immediately when scope allows no types.
	admitted := make(map[string]string)
	allowedTypes := e.scope.types()

	// Open one read transaction to capture seqno and scan allowed types.
	tx, err := e.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Discard()
	seedSeqno, err := tx.GetSeqno(ctx)
	if err != nil {
		return nil, 0, err
	}
	for _, typeID := range allowedTypes {
		startAfter := ""
		for {
			keys, more, err := tx.ListObjectsWithType(ctx, typeID, startAfter, readScopePageLimit)
			if err != nil {
				return nil, 0, err
			}
			for _, key := range keys {
				if e.scope.allowsKeyOfType(typeID, key) {
					admitted[key] = typeID
				}
			}
			if !more || len(keys) == 0 {
				break
			}
			startAfter = keys[len(keys)-1]
		}
	}
	return admitted, seedSeqno, nil
}

// collectTypeChangedKeys returns distinct keys whose <type> quad changed in
// changes and either were admitted or touched an allowed type.
func (e *scopedReadEngine) collectTypeChangedKeys(
	admitted map[string]string,
	changes *world.ChangeSet,
) []string {
	// Scan quads once for <type> predicates touching admitted keys or allowed types.
	typePred := world_types.TypePred.String()
	var keys []string
	var seen map[string]struct{}
	for _, q := range changes.Quads {
		if q.GetPredicate() != typePred {
			continue
		}
		subjKey, err := world.GraphValueToKey(q.GetSubject())
		if err != nil || subjKey == "" {
			continue
		}
		_, wasAdmitted := admitted[subjKey]
		objKey, err := world.GraphValueToKey(q.GetObj())
		isAllowedType := err == nil && strings.HasPrefix(objKey, world_types.TypesPrefix) &&
			e.scope.allowsKeyOfType(objKey[len(world_types.TypesPrefix):], subjKey)
		if !wasAdmitted && !isAllowedType {
			continue
		}
		if seen == nil {
			seen = make(map[string]struct{})
		}
		if _, dup := seen[subjKey]; !dup {
			seen[subjKey] = struct{}{}
			keys = append(keys, subjKey)
		}
	}
	return keys
}

// filterChangeSet updates admitted when <type> quads change and returns a
// ChangeSet containing only admitted keys and quads whose endpoints are admitted.
// Steady-state body updates with no <type> quads perform zero target tree reads.
func (e *scopedReadEngine) filterChangeSet(
	ctx context.Context,
	admitted map[string]string,
	changes *world.ChangeSet,
) (*world.ChangeSet, bool, error) {
	// Re-verify only keys whose <type> quad changed, keeping prior membership for deletions.
	typeChangedKeys := e.collectTypeChangedKeys(admitted, changes)
	var removed map[string]struct{}
	admittedChanged := false
	if len(typeChangedKeys) > 0 {
		typesByKey, err := e.lookupObjectTypesBatch(ctx, typeChangedKeys)
		if err != nil {
			return nil, false, err
		}
		for _, k := range typeChangedKeys {
			prevType, had := admitted[k]
			nextType := typesByKey[k]
			if nextType != "" && e.scope.allowsKeyOfType(nextType, k) {
				if !had || prevType != nextType {
					admitted[k] = nextType
					if !had {
						admittedChanged = true
					}
				}
			} else {
				// The key left the scope. A watch that resumes after that
				// never listed the key, but its caller may have read it.
				if had {
					delete(admitted, k)
					admittedChanged = true
				}
				if removed == nil {
					removed = make(map[string]struct{})
				}
				removed[k] = struct{}{}
			}
		}
	}

	// Filter changed keys strictly to admitted keys and keys that just left the scope.
	isVisibleKey := func(k string) bool {
		if _, ok := admitted[k]; ok {
			return true
		}
		_, wasRemoved := removed[k]
		return wasRemoved
	}
	var outKeys []string
	for _, k := range changes.Keys {
		if isVisibleKey(k) {
			outKeys = append(outKeys, k)
		}
	}

	// Filter changed quads so both endpoints are within the admitted set.
	var outQuads []world.GraphQuad
	for _, q := range changes.Quads {
		if e.quadVisibleInAdmitted(q, isVisibleKey) {
			outQuads = append(outQuads, q)
		}
	}
	if len(outKeys) == 0 && len(outQuads) == 0 {
		return nil, admittedChanged, nil
	}
	return &world.ChangeSet{Keys: outKeys, Quads: outQuads}, admittedChanged, nil
}

// quadVisibleInAdmitted checks whether q may be emitted to a scoped watcher.
func (e *scopedReadEngine) quadVisibleInAdmitted(q world.GraphQuad, isVisibleKey func(string) bool) bool {
	// Verify subject visibility and then object or type-target visibility.
	subjKey, err := world.GraphValueToKey(q.GetSubject())
	if err != nil || !isVisibleKey(subjKey) {
		return false
	}
	if q.GetPredicate() == world_types.TypePred.String() {
		objKey, err := world.GraphValueToKey(q.GetObj())
		if err != nil || !strings.HasPrefix(objKey, world_types.TypesPrefix) {
			return false
		}
		return e.scope.allowsKeyOfType(objKey[len(world_types.TypesPrefix):], subjKey)
	}
	if objKey, err := world.GraphValueToKey(q.GetObj()); err == nil {
		return isVisibleKey(objKey)
	}
	return true
}

// lookupObjectTypesBatch resolves current object types for keys in one target read tx.
func (e *scopedReadEngine) lookupObjectTypesBatch(ctx context.Context, keys []string) (map[string]string, error) {
	tx, err := e.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	return lookupObjectTypesInState(ctx, tx, keys)
}

// verifyKeysEngine validates keys against scope in one target read transaction.
func (e *scopedReadEngine) verifyKeysEngine(ctx context.Context, keys []string) error {
	tx, err := e.engine.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	return verifyKeysInState(ctx, tx, e.scope, keys)
}

// buildAllowedTypePatterns builds graph patterns indexing allowed <type> quads by object value.
func buildAllowedTypePatterns(allowedTypes []string) []world.GraphQuad {
	patterns := make([]world.GraphQuad, 0, len(allowedTypes))
	typePred := world_types.TypePred.String()
	for _, typeID := range allowedTypes {
		patterns = append(patterns, world.NewGraphQuad(
			"",
			typePred,
			world_types.BuildTypeQuadValue(typeID).String(),
			"",
		))
	}
	return patterns
}

// buildScopedChangeInterest builds a named interest covering admitted keys and typePatterns.
func buildScopedChangeInterest(admitted map[string]string, typePatterns []world.GraphQuad) (*world.ChangeInterest, error) {
	if len(admitted) == 0 && len(typePatterns) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(admitted))
	for k := range admitted {
		keys = append(keys, k)
	}
	return world.NewNamedInterest(keys, typePatterns)
}

// lookupObjectTypesInState reads the <type> quad of each key in one batched lookup.
func lookupObjectTypesInState(ctx context.Context, ws world.WorldState, keys []string) (map[string]string, error) {
	// Return early on empty key slice.
	out := make(map[string]string, len(keys))
	if len(keys) == 0 {
		return out, nil
	}

	// Query all type quads in one batched graph lookup.
	typePred := world_types.TypePred.String()
	filters := make([]world.GraphQuad, len(keys))
	for i, k := range keys {
		filters[i] = world.NewGraphQuadWithKeys(k, typePred, "", "")
	}
	results, err := ws.LookupGraphQuadsBatch(ctx, filters, 8)
	if err != nil {
		return nil, err
	}
	for i, quads := range results {
		for _, q := range quads {
			objKey, err := world.GraphValueToKey(q.GetObj())
			if err != nil {
				continue
			}
			if strings.HasPrefix(objKey, world_types.TypesPrefix) {
				out[keys[i]] = objKey[len(world_types.TypesPrefix):]
				break
			}
		}
	}
	return out, nil
}

// verifyKeysInState checks that every requested key is allowed by scope (or
// absent when its key prefix could match scope), refusing any out-of-scope
// object or disallowed prefix with cross-space/unbridged.
func verifyKeysInState(ctx context.Context, ws world.WorldState, scope *worldReadScope, keys []string) error {
	// Reject any key whose prefix cannot match any granted scope before reading.
	if len(keys) == 0 {
		return nil
	}
	unique := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if !scope.couldAllowKey(k) {
			return unbridgedScopeErr("object key " + k + " is outside granted cross-space world scope")
		}
		if _, dup := seen[k]; !dup {
			seen[k] = struct{}{}
			unique = append(unique, k)
		}
	}

	// Verify object types in one batched graph lookup and check untyped keys in one root-ref batch.
	typesByKey, err := lookupObjectTypesInState(ctx, ws, unique)
	if err != nil {
		return err
	}
	var untyped []string
	for _, k := range unique {
		typeID := typesByKey[k]
		if typeID != "" {
			if !scope.allowsKeyOfType(typeID, k) {
				return unbridgedScopeErr("object " + k + " of type " + typeID + " is outside granted cross-space world scope")
			}
			continue
		}
		untyped = append(untyped, k)
	}
	if len(untyped) > 0 {
		refs, err := world.GetObjectRootRefsBatch(ctx, ws, untyped)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if ref.Exists {
				return unbridgedScopeErr("untyped object " + ref.ObjectKey + " is outside granted cross-space world scope")
			}
		}
	}
	return nil
}

// scopedReadTx implements world.Tx over a read-only target transaction.
type scopedReadTx struct {
	scopedReadWorldState
	// tx is the underlying read-only target transaction.
	tx world.Tx
	// stop releases the lease context tx was opened with.
	stop func()
}

// Commit refuses commits on a read-only cross-Space transaction.
func (t *scopedReadTx) Commit(ctx context.Context) error {
	if err := checkLeaseCtx(ctx, t.leaseCtx); err != nil {
		return err
	}
	return unbridgedScopeErr("cross-space world view is read-only")
}

// Discard releases the underlying target read transaction.
func (t *scopedReadTx) Discard() {
	t.tx.Discard()
	t.stop()
}

// scopedReadWorldState implements world.WorldState enforcing WorldReadScope
// over a pinned read-only target transaction.
type scopedReadWorldState struct {
	// leaseCtx ends when the cross-Space lease terminates.
	leaseCtx context.Context
	// base is the underlying read-only target WorldState transaction.
	base world.WorldState
	// scope holds the compiled WorldReadScope allow-list.
	scope *worldReadScope
}

// readScopeProvider exposes a scoped WorldState's compiled allow-list for
// anonymous scope-hash calculation in reuse telemetry.
type readScopeProvider interface {
	readScope() *worldReadScope
}

// readScope returns the compiled allow-list enforced by this read-scoped state.
func (s *scopedReadWorldState) readScope() *worldReadScope {
	return s.scope
}

// GetReadOnly always returns true for a cross-Space read view.
func (*scopedReadWorldState) GetReadOnly() bool {
	return true
}

// Sync refuses durability fences on a read-only cross-Space view.
func (s *scopedReadWorldState) Sync(ctx context.Context) (bool, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return false, err
	}
	return false, unbridgedScopeErr("cross-space world view is read-only")
}

// ListObjectsWithType refuses ungranted types and enforces key_prefix narrowing.
func (s *scopedReadWorldState) ListObjectsWithType(
	ctx context.Context,
	typeID, startAfter string,
	limit uint32,
) ([]string, bool, error) {
	// Verify lease and type admission.
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, false, err
	}
	if !s.scope.allowsType(typeID) {
		return nil, false, unbridgedScopeErr("object type " + typeID + " is outside granted cross-space world scope")
	}

	// Fast path when typeID has no key_prefix narrowing.
	if !s.scope.hasTypePrefixNarrowing(typeID) {
		return s.base.ListObjectsWithType(ctx, typeID, startAfter, limit)
	}

	// Page through underlying type index and retain only keys matching prefixes.
	limitInt := int(limit)
	out := make([]string, 0, min(limit, readScopePageLimit))
	cursor := startAfter
	for {
		pageLimit := readScopePageLimit
		if limitInt > 0 {
			remaining := limitInt - len(out)
			if remaining <= 0 {
				// Probe one extra key to compute accurate more flag.
				probe, _, err := s.base.ListObjectsWithType(ctx, typeID, cursor, readScopePageLimit)
				if err != nil {
					return nil, false, err
				}
				for _, k := range probe {
					if s.scope.allowsKeyOfType(typeID, k) {
						return out, true, nil
					}
				}
				if len(probe) < int(readScopePageLimit) {
					return out, false, nil
				}
				cursor = probe[len(probe)-1]
				continue
			}
			if remaining < int(readScopePageLimit) {
				if remaining < 64 {
					pageLimit = 64
				} else {
					pageLimit = uint32(remaining) // #nosec G115 -- bounded by [64, readScopePageLimit]
				}
			}
		}
		keys, more, err := s.base.ListObjectsWithType(ctx, typeID, cursor, pageLimit)
		if err != nil {
			return nil, false, err
		}
		for i, k := range keys {
			if !s.scope.allowsKeyOfType(typeID, k) {
				continue
			}
			out = append(out, k)
			if limitInt > 0 && len(out) == limitInt {
				// Check remaining keys in this page for more before issuing another read.
				for _, rem := range keys[i+1:] {
					if s.scope.allowsKeyOfType(typeID, rem) {
						return out, true, nil
					}
				}
				if !more {
					return out, false, nil
				}
				cursor = keys[len(keys)-1]
				break
			}
		}
		if !more || len(keys) == 0 {
			return out, false, nil
		}
		if limitInt == 0 || len(out) < limitInt {
			cursor = keys[len(keys)-1]
		}
	}
}

// ListTypeCounts returns counts restricted strictly to granted types.
func (s *scopedReadWorldState) ListTypeCounts(ctx context.Context) ([]*world.TypeCount, error) {
	// Verify lease before reading.
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}

	// Filter type counts to granted types, computing exact prefix counts when narrowed.
	raw, err := s.base.ListTypeCounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*world.TypeCount, 0, len(s.scope.allowedTypes))
	for _, tc := range raw {
		typeID := tc.GetTypeId()
		if !s.scope.allowsType(typeID) {
			continue
		}
		if !s.scope.hasTypePrefixNarrowing(typeID) {
			out = append(out, tc)
			continue
		}
		keys, _, err := s.ListObjectsWithType(ctx, typeID, "", 0)
		if err != nil {
			return nil, err
		}
		if len(keys) > 0 {
			out = append(out, &world.TypeCount{TypeId: typeID, Count: uint64(len(keys))})
		}
	}
	return out, nil
}

// BuildStorageCursor refuses raw storage cursors on a read-scoped state.
func (s *scopedReadWorldState) BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	return nil, unbridgedScopeErr("raw storage cursors are not permitted on a cross-space world view")
}

// AccessWorldState refuses raw World root cursors on a read-scoped state.
func (s *scopedReadWorldState) AccessWorldState(
	ctx context.Context,
	_ *bucket.ObjectRef,
	_ func(*bucket_lookup.Cursor) error,
) error {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return err
	}
	return unbridgedScopeErr("raw world root access is not permitted on a cross-space world view")
}

// StageWorldState refuses staging on a read-only cross-Space state.
func (s *scopedReadWorldState) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	return nil, unbridgedScopeErr("cross-space world view is read-only")
}

// GetObject checks key against scope before returning a read-only ObjectState wrapper.
func (s *scopedReadWorldState) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	// Verify lease and scope admission before exposing the object handle.
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, false, err
	}
	if err := verifyKeysInState(ctx, s.base, s.scope, []string{key}); err != nil {
		return nil, false, err
	}

	// Read and wrap the admitted object as read-only.
	obj, exists, err := s.base.GetObject(ctx, key)
	if err != nil || !exists {
		world.ReleaseObjectState(obj)
		return nil, exists, err
	}
	return &scopedReadObjectState{
		leaseCtx: s.leaseCtx,
		obj:      obj,
	}, true, nil
}

// IterateObjects yields only keys admitted by scope matching prefix.
func (s *scopedReadWorldState) IterateObjects(ctx context.Context, prefix string, reversed bool) world.ObjectIterator {
	// Check lease before building the filtered key list.
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return &scopedReadObjectIterator{err: err}
	}

	// Collect keys from allowed types matching prefix so unrelated types are never scanned.
	seen := make(map[string]struct{})
	var keys []string
	for _, typeID := range s.scope.types() {
		startAfter := ""
		for {
			page, more, err := s.base.ListObjectsWithType(ctx, typeID, startAfter, readScopePageLimit)
			if err != nil {
				return &scopedReadObjectIterator{err: err}
			}
			for _, k := range page {
				if !strings.HasPrefix(k, prefix) || !s.scope.allowsKeyOfType(typeID, k) {
					continue
				}
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					keys = append(keys, k)
				}
			}
			if !more || len(page) == 0 {
				break
			}
			startAfter = page[len(page)-1]
		}
	}
	slices.Sort(keys)
	if reversed {
		slices.Reverse(keys)
	}
	return &scopedReadObjectIterator{
		keys:     keys,
		reversed: reversed,
		idx:      -1,
	}
}

// CreateObject refuses writes on a read-only cross-Space view.
func (s *scopedReadWorldState) CreateObject(ctx context.Context, _ string, _ *bucket.ObjectRef) (world.ObjectState, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	return nil, unbridgedScopeErr("cross-space world view is read-only")
}

// RenameObject refuses writes on a read-only cross-Space view.
func (s *scopedReadWorldState) RenameObject(ctx context.Context, _, _ string, _ bool) (world.ObjectState, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	return nil, unbridgedScopeErr("cross-space world view is read-only")
}

// DeleteObject refuses writes on a read-only cross-Space view.
func (s *scopedReadWorldState) DeleteObject(ctx context.Context, _ string) (bool, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return false, err
	}
	return false, unbridgedScopeErr("cross-space world view is read-only")
}

// DeleteObjects refuses writes on a read-only cross-Space view.
func (s *scopedReadWorldState) DeleteObjects(ctx context.Context, _ []string) ([]bool, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	return nil, unbridgedScopeErr("cross-space world view is read-only")
}

// HasObject checks scope admission before reporting object existence.
func (s *scopedReadWorldState) HasObject(ctx context.Context, key string) (bool, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return false, err
	}
	if err := verifyKeysInState(ctx, s.base, s.scope, []string{key}); err != nil {
		return false, err
	}
	return s.base.HasObject(ctx, key)
}

// GetObjectBodiesBatchPage verifies all requested keys against scope and reads
// their bodies in the single pinned target read transaction.
func (s *scopedReadWorldState) GetObjectBodiesBatchPage(
	ctx context.Context,
	keys []string,
	byteBudget int,
) ([]*world.ObjectBody, uint32, uint64, error) {
	// Check lease and verify all requested keys in the pinned read transaction.
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, 0, 0, err
	}
	if err := verifyKeysInState(ctx, s.base, s.scope, keys); err != nil {
		return nil, 0, 0, err
	}
	return s.base.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
}

// AccessCayleyGraph refuses unfiltered Cayley handles on a cross-Space view.
func (s *scopedReadWorldState) AccessCayleyGraph(
	ctx context.Context,
	_ bool,
	_ func(ctx context.Context, h world.CayleyHandle) error,
) error {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return err
	}
	return unbridgedScopeErr("direct Cayley graph handles are not permitted on a cross-space world view")
}

// LookupGraphQuads checks filter endpoints and filters returned quads so both
// endpoints satisfy scope. When limit > 0, it streams in bounded chunks and
// stops as soon as limit admitted quads are collected.
func (s *scopedReadWorldState) LookupGraphQuads(
	ctx context.Context,
	filter world.GraphQuad,
	limit uint32,
) ([]world.GraphQuad, error) {
	// Verify lease and any explicitly requested filter endpoints.
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	if err := s.verifyQuadFilters(ctx, s.base, []world.GraphQuad{filter}); err != nil {
		return nil, err
	}

	// Stream chunks when limit > 0 so selective queries stop early.
	if limit > 0 {
		const chunkSize = 64
		limitInt := int(limit)
		var out []world.GraphQuad
		chunk := make([]world.GraphQuad, 0, chunkSize)
		stopErr := errScopedQuadLimitReached
		flush := func() error {
			// Check whether the accumulated chunk needs filtering before hitting limit.
			if len(chunk) == 0 {
				return nil
			}
			rem := limitInt - len(out)
			if rem <= 0 {
				return stopErr
			}

			// Filter the chunk in one batch and stop once limit is reached.
			filtered, err := s.filterQuadsBatch(ctx, s.base, chunk, uint32(min(rem, chunkSize))) // #nosec G115 -- bounded by [1, chunkSize]
			chunk = chunk[:0]
			if err != nil {
				return err
			}
			out = append(out, filtered...)
			if len(out) >= limitInt {
				return stopErr
			}
			return nil
		}
		err := s.base.IterateGraphQuads(ctx, filter, func(q world.GraphQuad) error {
			chunk = append(chunk, q)
			if len(chunk) >= chunkSize {
				return flush()
			}
			return nil
		})
		if err != nil && !errors.Is(err, stopErr) {
			return nil, err
		}
		if err == nil {
			if ferr := flush(); ferr != nil && !errors.Is(ferr, stopErr) {
				return nil, ferr
			}
		}
		return out, nil
	}

	// Unbounded query: fetch all matching quads and filter in one batch.
	raw, err := s.base.LookupGraphQuads(ctx, filter, 0)
	if err != nil {
		return nil, err
	}
	return s.filterQuadsBatch(ctx, s.base, raw, 0)
}

// errScopedQuadLimitReached is a sentinel stopping IterateGraphQuads once limit is met.
var errScopedQuadLimitReached = unbridgedScopeErr("scoped quad limit reached")

// IterateGraphQuads streams only quads whose endpoints both satisfy scope.
func (s *scopedReadWorldState) IterateGraphQuads(
	ctx context.Context,
	filter world.GraphQuad,
	cb func(world.GraphQuad) error,
) error {
	quads, err := s.LookupGraphQuads(ctx, filter, 0)
	if err != nil {
		return err
	}
	for _, q := range quads {
		if err := cb(q); err != nil {
			return err
		}
	}
	return nil
}

// LookupGraphQuadsBatch checks all filters and filters all returned quad groups
// using a single batched endpoint verification pass.
func (s *scopedReadWorldState) LookupGraphQuadsBatch(
	ctx context.Context,
	filters []world.GraphQuad,
	limitPerFilter uint32,
) ([][]world.GraphQuad, error) {
	// Check lease and verify all explicit filter endpoints in one batch.
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	if err := s.verifyQuadFilters(ctx, s.base, filters); err != nil {
		return nil, err
	}

	// Fetch candidate quads in one batch and resolve all endpoint types once.
	rawGroups, err := s.base.LookupGraphQuadsBatch(ctx, filters, 0)
	if err != nil {
		return nil, err
	}
	return s.filterQuadGroupsBatch(ctx, s.base, rawGroups, limitPerFilter)
}

// ListGraphEdgeBuckets verifies origin keys and filters edge targets by scope.
func (s *scopedReadWorldState) ListGraphEdgeBuckets(
	ctx context.Context,
	query *world.GraphEdgeBucketQuery,
) ([]*world.GraphEdgeBucket, error) {
	// Verify lease and all requested origin object keys.
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	if query == nil {
		return nil, nil
	}
	if err := verifyKeysInState(ctx, s.base, s.scope, query.OriginObjectKeys); err != nil {
		return nil, err
	}

	// Fetch raw edge buckets and collect outgoing and incoming quads for batch filtering.
	raw, err := s.base.ListGraphEdgeBuckets(ctx, query)
	if err != nil {
		return nil, err
	}
	groups := make([][]world.GraphQuad, 0, len(raw)*2)
	for _, b := range raw {
		groups = append(groups, b.Outgoing, b.Incoming)
	}

	// Filter all bucket edges in one batched type lookup and rebuild the buckets.
	filteredGroups, err := s.filterQuadGroupsBatch(ctx, s.base, groups, 0)
	if err != nil {
		return nil, err
	}
	out := make([]*world.GraphEdgeBucket, len(raw))
	for i, b := range raw {
		copyBucket := *b
		copyBucket.Outgoing = filteredGroups[i*2]
		copyBucket.Incoming = filteredGroups[i*2+1]
		out[i] = &copyBucket
	}
	return out, nil
}

// QueryGraphPath refuses arbitrary graph path traversal when out-of-scope edges
// could be crossed; callers should use LookupGraphQuads on admitted keys.
func (s *scopedReadWorldState) QueryGraphPath(
	ctx context.Context,
	_ *world.GraphPathQuery,
) (*world.GraphPathQueryResult, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return nil, err
	}
	return nil, unbridgedScopeErr("QueryGraphPath is not permitted on a cross-space world view")
}

// SetGraphQuad refuses writes on a read-only cross-Space view.
func (s *scopedReadWorldState) SetGraphQuad(ctx context.Context, _ world.GraphQuad) error {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return err
	}
	return unbridgedScopeErr("cross-space world view is read-only")
}

// DeleteGraphQuad refuses writes on a read-only cross-Space view.
func (s *scopedReadWorldState) DeleteGraphQuad(ctx context.Context, _ world.GraphQuad) error {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return err
	}
	return unbridgedScopeErr("cross-space world view is read-only")
}

// DeleteGraphObject refuses writes on a read-only cross-Space view.
func (s *scopedReadWorldState) DeleteGraphObject(ctx context.Context, _ string) error {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return err
	}
	return unbridgedScopeErr("cross-space world view is read-only")
}

// ApplyWorldOp refuses World operations on a read-only cross-Space view.
func (s *scopedReadWorldState) ApplyWorldOp(
	ctx context.Context,
	_ world.Operation,
	_ peer.ID,
) (uint64, bool, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return 0, false, err
	}
	return 0, false, unbridgedScopeErr("cross-space world view is read-only")
}

// GetSeqno returns the World state's sequence number after checking the lease.
func (s *scopedReadWorldState) GetSeqno(ctx context.Context) (uint64, error) {
	if err := checkLeaseCtx(ctx, s.leaseCtx); err != nil {
		return 0, err
	}
	return s.base.GetSeqno(ctx)
}

// WaitSeqno waits for value while bound to leaseCtx.
func (s *scopedReadWorldState) WaitSeqno(ctx context.Context, value uint64) (uint64, error) {
	// Wait under the combined lease context and report lease errors cleanly.
	waitCtx, stop := withLeaseCtx(ctx, s.leaseCtx)
	defer stop()
	seqno, err := s.base.WaitSeqno(waitCtx, value)
	if err != nil && s.leaseCtx != nil && s.leaseCtx.Err() != nil {
		return 0, leaseCauseErr(s.leaseCtx)
	}
	return seqno, err
}

// verifyQuadFilters refuses any explicit subject or object key across filters
// that is outside the granted WorldReadScope in one batched lookup.
func (s *scopedReadWorldState) verifyQuadFilters(ctx context.Context, ws world.WorldState, filters []world.GraphQuad) error {
	// Collect explicit subject and object keys from every filter.
	var keysToCheck []string
	typePred := world_types.TypePred.String()
	for _, filter := range filters {
		if filter == nil {
			continue
		}
		if subj := filter.GetSubject(); subj != "" {
			if k, err := world.GraphValueToKey(subj); err == nil && k != "" {
				keysToCheck = append(keysToCheck, k)
			}
		}
		if obj := filter.GetObj(); obj != "" {
			if k, err := world.GraphValueToKey(obj); err == nil && k != "" {
				if filter.GetPredicate() == typePred && strings.HasPrefix(k, world_types.TypesPrefix) {
					typeID := k[len(world_types.TypesPrefix):]
					if !s.scope.allowsType(typeID) {
						return unbridgedScopeErr("object type " + typeID + " is outside granted cross-space world scope")
					}
				} else {
					keysToCheck = append(keysToCheck, k)
				}
			}
		}
	}
	if len(keysToCheck) == 0 {
		return nil
	}
	return verifyKeysInState(ctx, ws, s.scope, keysToCheck)
}

// filterQuadsBatch keeps only quads whose subject and object endpoints are both
// admitted by scope, checking all distinct candidate keys in one batched lookup.
func (s *scopedReadWorldState) filterQuadsBatch(
	ctx context.Context,
	ws world.WorldState,
	quads []world.GraphQuad,
	limit uint32,
) ([]world.GraphQuad, error) {
	// Delegate to the grouped batch filter for one group.
	groups, err := s.filterQuadGroupsBatch(ctx, ws, [][]world.GraphQuad{quads}, limit)
	if err != nil || len(groups) == 0 {
		return nil, err
	}
	return groups[0], nil
}

// filterQuadGroupsBatch resolves all distinct endpoint keys across groups in
// one batched type lookup and filters every group by both endpoints.
func (s *scopedReadWorldState) filterQuadGroupsBatch(
	ctx context.Context,
	ws world.WorldState,
	groups [][]world.GraphQuad,
	limitPerGroup uint32,
) ([][]world.GraphQuad, error) {
	// Collect all distinct object keys referenced across every group.
	typePred := world_types.TypePred.String()
	keySet := make(map[string]struct{})
	var keys []string
	addKey := func(k string) {
		if k == "" {
			return
		}
		if _, ok := keySet[k]; !ok {
			keySet[k] = struct{}{}
			keys = append(keys, k)
		}
	}
	for _, group := range groups {
		for _, q := range group {
			if subjKey, err := world.GraphValueToKey(q.GetSubject()); err == nil {
				addKey(subjKey)
			}
			if q.GetPredicate() != typePred {
				if objKey, err := world.GraphValueToKey(q.GetObj()); err == nil {
					addKey(objKey)
				}
			}
		}
	}

	// Resolve all endpoint types in one batched graph lookup.
	typesByKey, err := lookupObjectTypesInState(ctx, ws, keys)
	if err != nil {
		return nil, err
	}
	isAdmitted := func(k string) bool {
		t := typesByKey[k]
		return t != "" && s.scope.allowsKeyOfType(t, k)
	}

	// Filter each group independently using the shared endpoint type map.
	limitInt := int(limitPerGroup)
	out := make([][]world.GraphQuad, len(groups))
	for i, group := range groups {
		if len(group) == 0 {
			continue
		}
		kept := make([]world.GraphQuad, 0, len(group))
		for _, q := range group {
			subjKey, err := world.GraphValueToKey(q.GetSubject())
			if err != nil || !isAdmitted(subjKey) {
				continue
			}
			if q.GetPredicate() == typePred {
				objKey, err := world.GraphValueToKey(q.GetObj())
				if err != nil || !strings.HasPrefix(objKey, world_types.TypesPrefix) {
					continue
				}
				if !s.scope.allowsKeyOfType(objKey[len(world_types.TypesPrefix):], subjKey) {
					continue
				}
			} else if objKey, err := world.GraphValueToKey(q.GetObj()); err == nil {
				if !isAdmitted(objKey) {
					continue
				}
			}
			kept = append(kept, q)
			if limitInt > 0 && len(kept) >= limitInt {
				break
			}
		}
		out[i] = kept
	}
	return out, nil
}

// scopedReadObjectState implements world.ObjectState for an admitted object,
// enforcing read-only access and preventing arbitrary root-ref overrides.
type scopedReadObjectState struct {
	// leaseCtx ends when the cross-Space lease terminates.
	leaseCtx context.Context
	// obj is the underlying admitted object handle.
	obj world.ObjectState
}

// GetKey returns the admitted object's key.
func (o *scopedReadObjectState) GetKey() string {
	return o.obj.GetKey()
}

// GetRootRef returns the admitted object's root reference and revision.
func (o *scopedReadObjectState) GetRootRef(ctx context.Context) (*bucket.ObjectRef, uint64, error) {
	if err := checkLeaseCtx(ctx, o.leaseCtx); err != nil {
		return nil, 0, err
	}
	return o.obj.GetRootRef(ctx)
}

// AccessWorldState opens a cursor strictly at the admitted object's own root;
// non-nil caller-supplied refs are refused to prevent arbitrary block probing.
func (o *scopedReadObjectState) AccessWorldState(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	// Check lease and refuse caller-supplied ref overrides.
	if err := checkLeaseCtx(ctx, o.leaseCtx); err != nil {
		return err
	}
	if !ref.GetRootRef().GetEmpty() || ref.GetBucketId() != "" {
		return unbridgedScopeErr("explicit object ref overrides are not permitted on a cross-space world view")
	}
	return o.obj.AccessWorldState(ctx, nil, cb)
}

// SetRootRef refuses writes on a read-only cross-Space object handle.
func (o *scopedReadObjectState) SetRootRef(ctx context.Context, _, _ *bucket.ObjectRef) (uint64, error) {
	if err := checkLeaseCtx(ctx, o.leaseCtx); err != nil {
		return 0, err
	}
	return 0, unbridgedScopeErr("cross-space world view is read-only")
}

// ApplyObjectOp refuses writes on a read-only cross-Space object handle.
func (o *scopedReadObjectState) ApplyObjectOp(ctx context.Context, _ world.Operation, _ peer.ID) (uint64, bool, error) {
	if err := checkLeaseCtx(ctx, o.leaseCtx); err != nil {
		return 0, false, err
	}
	return 0, false, unbridgedScopeErr("cross-space world view is read-only")
}

// IncrementRev refuses writes on a read-only cross-Space object handle.
func (o *scopedReadObjectState) IncrementRev(ctx context.Context) (uint64, error) {
	if err := checkLeaseCtx(ctx, o.leaseCtx); err != nil {
		return 0, err
	}
	return 0, unbridgedScopeErr("cross-space world view is read-only")
}

// WaitRev waits on the admitted object's revision while bound to leaseCtx.
func (o *scopedReadObjectState) WaitRev(ctx context.Context, rev uint64, ignoreNotFound bool) (uint64, error) {
	// Wait under the combined lease context and report lease errors cleanly.
	waitCtx, stop := withLeaseCtx(ctx, o.leaseCtx)
	defer stop()
	nextRev, err := o.obj.WaitRev(waitCtx, rev, ignoreNotFound)
	if err != nil && o.leaseCtx != nil && o.leaseCtx.Err() != nil {
		return 0, leaseCauseErr(o.leaseCtx)
	}
	return nextRev, err
}

// GetModSeqno returns the admitted object's last modification seqno.
func (o *scopedReadObjectState) GetModSeqno(ctx context.Context) (uint64, error) {
	if err := checkLeaseCtx(ctx, o.leaseCtx); err != nil {
		return 0, err
	}
	return o.obj.GetModSeqno(ctx)
}

// Release forwards object-state release to the underlying handle when supported.
func (o *scopedReadObjectState) Release() {
	world.ReleaseObjectState(o.obj)
}

// scopedReadObjectIterator iterates a pre-filtered sorted slice of admitted keys.
type scopedReadObjectIterator struct {
	// keys holds the admitted keys in iteration order.
	keys []string
	// reversed reports whether keys is ordered descending.
	reversed bool
	// idx is the current position (-1 before first Next/Seek).
	idx int
	// closed marks the iterator closed.
	closed bool
	// err holds any initialization error.
	err error
}

// Err returns any error on the iterator.
func (it *scopedReadObjectIterator) Err() error {
	return it.err
}

// Valid reports whether the iterator points to a valid entry.
func (it *scopedReadObjectIterator) Valid() bool {
	return !it.closed && it.err == nil && it.idx >= 0 && it.idx < len(it.keys)
}

// Key returns the current key when valid.
func (it *scopedReadObjectIterator) Key() string {
	if !it.Valid() {
		return ""
	}
	return it.keys[it.idx]
}

// Next advances to the next admitted key.
func (it *scopedReadObjectIterator) Next() bool {
	if it.closed || it.err != nil {
		return false
	}
	it.idx++
	return it.Valid()
}

// Seek moves the iterator to the first key >= k (or <= k when reversed).
func (it *scopedReadObjectIterator) Seek(k string) error {
	// Find the first admitted key satisfying the seek direction.
	if it.closed || it.err != nil {
		return it.err
	}
	if k == "" {
		it.idx = 0
		return nil
	}
	for i, key := range it.keys {
		if (!it.reversed && key >= k) || (it.reversed && key <= k) {
			it.idx = i
			return nil
		}
	}
	it.idx = len(it.keys)
	return nil
}

// Close releases the iterator.
func (it *scopedReadObjectIterator) Close() {
	it.closed = true
}

// _ are compile-time interface assertions.
var (
	_ world.Engine               = (*scopedReadEngine)(nil)
	_ world.IndexedChangeWatcher = (*scopedReadEngine)(nil)
	_ world.Tx                   = (*scopedReadTx)(nil)
	_ world.WorldState           = (*scopedReadWorldState)(nil)
	_ world.ObjectState          = (*scopedReadObjectState)(nil)
	_ world.ObjectIterator       = (*scopedReadObjectIterator)(nil)
)
