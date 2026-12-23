package space_world_test

import (
	"bytes"
	"context"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/bldr/storage"
	storage_inmem "github.com/s4wave/spacewave/bldr/storage/inmem"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider "github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	"github.com/s4wave/spacewave/db/volume"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	"github.com/s4wave/spacewave/db/volume/device"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// adapterFixture is a Space on the local provider served by the Space World
// controller.
type adapterFixture struct {
	// tb is the testbed.
	tb *testbed.Testbed
	// ref is the Space's SharedObject.
	ref *sobject.SharedObjectRef
	// engineID is the World engine ID.
	engineID string
	// volume is the account's Volume.
	volume volume.Volume
	// frees is set when the Volume's collector frees at once.
	frees bool
	// freed counts the blocks the collections freed.
	freed uint64
	// passes are the results of the last collect's passes.
	passes []block_gc.CollectResult
	// maxPending bounds the pages the adapter keeps, zero for its default
	// bound.
	maxPending uint64
	// acc is the provider account.
	acc *provider_local.ProviderAccount
	// opts are the options the fixture boots with.
	opts fixtureOpts
	// bootDev is this boot's handle on opts.dev, or nil.
	bootDev *bootDevice
	// halt stops this boot's provider and testbed.
	halt func()
}

// fixtureOpts selects how a fixture stores its Space.
type fixtureOpts struct {
	// sql makes an SQL location the account's primary store with creds.
	sql   *account_settings.SqlLocation
	creds *block_store_s3.Credentials
	// frees has the account's Volume free every block no root holds, at
	// once, whenever the test collects.
	frees bool
	// maxPending bounds the pages the adapter keeps, zero for its default
	// bound.
	maxPending uint64
	// opTypes resolves the operation types, or nil for the mock operations.
	opTypes *space_world.OpTypes
	// dev keeps every Volume of the storage in an s4db database on a device
	// that can lose power, so the test can cut power and boot again
	// (powerCut). Its Volumes free at once, so set frees with it.
	dev *device.Memory
	// countOnly checkpoints only at sobject.MinCheckpointOperations stable
	// operations, with no CheckpointDeadline, so a slow run cannot store a
	// deadline checkpoint inside a measured commit.
	countOnly bool
	// deadline is the provider's checkpoint_deadline, empty for its default.
	deadline string
	// flushDelay is how long each flush of dev takes.
	flushDelay time.Duration
}

// newAdapterFixture creates a Space on a local provider.
func newAdapterFixture(t *testing.T) *adapterFixture {
	return newAdapterFixtureOn(t, fixtureOpts{})
}

// collect runs the account Volume's collector until a pass leaves no work,
// when the fixture frees.
func (f *adapterFixture) collect(t *testing.T) {
	t.Helper()
	if !f.frees {
		return
	}
	collector := f.volume.(volume.Collector)
	f.passes = f.passes[:0]
	for range 64 {
		res, err := collector.Collect(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		f.passes = append(f.passes, res)
		f.freed += res.Freed
		if !res.More {
			return
		}
	}
	t.Fatal("collection did not finish")
}

// collectReport describes the last collect for a failure: each pass's
// result and the Volume's liveness state after it. A pass that reports
// Unadopted returned the Volume to unadopted for a recount, which the flip
// does only for a rewritten list, and an unadopted Volume frees nothing
// until its adoption ends.
func (f *adapterFixture) collectReport(ctx context.Context) string {
	report := fmt.Sprintf("collect passes %+v", f.passes)
	reader, ok := f.volume.(interface {
		ReadLiveness(context.Context) (*block_gc.LivenessState, bool, error)
	})
	if !ok {
		return report + "; the Volume reads no liveness state"
	}
	state, parked, err := reader.ReadLiveness(ctx)
	return fmt.Sprintf("%s; liveness state {%v}, parked %v, err %v", report, state, parked, err)
}

// sqlTestLocation returns the database BLOCK_STORE_SQL_TEST_HOST selects, such
// as a MariaDB container, with its credentials, and skips the test without
// one.
func sqlTestLocation(t *testing.T) (*account_settings.SqlLocation, *block_store_s3.Credentials) {
	t.Helper()
	host := os.Getenv("BLOCK_STORE_SQL_TEST_HOST")
	if host == "" {
		t.Skip("BLOCK_STORE_SQL_TEST_HOST names no MySQL-compatible server")
	}
	port, _ := strconv.ParseUint(os.Getenv("BLOCK_STORE_SQL_TEST_PORT"), 10, 32)
	location := &account_settings.SqlLocation{
		Host:        host,
		Port:        uint32(port),
		Database:    os.Getenv("BLOCK_STORE_SQL_TEST_DATABASE"),
		TablePrefix: "adapter_" + strconv.FormatInt(time.Now().UnixNano(), 36) + "_",
	}
	creds := &block_store_s3.Credentials{
		AccessKeyId:     os.Getenv("BLOCK_STORE_SQL_TEST_USER"),
		SecretAccessKey: os.Getenv("BLOCK_STORE_SQL_TEST_PASSWORD"),
	}
	return location, creds
}

// newAdapterFixtureOn creates a Space on a local provider as opts select.
func newAdapterFixtureOn(t *testing.T, opts fixtureOpts) *adapterFixture {
	// Boot the testbed and the provider account.
	t.Helper()
	ctx := t.Context()
	f := &adapterFixture{engineID: "test-space-world", frees: opts.frees, maxPending: opts.maxPending, opts: opts}
	soProv := f.boot(t)

	// Make the SQL location the account's primary store.
	acc := f.acc
	if opts.sql != nil {
		acc.SetSQLPrimary(true)
		backendID, check, err := acc.StorageBackends().AddSQLStorageBackend(ctx, "sql", opts.sql, opts.creds, true)
		if err != nil || backendID == "" {
			t.Fatalf("add the SQL backend: %v %v", check, err)
		}
	}
	ref, err := soProv.CreateSharedObject(ctx, "test-space", &sobject.SharedObjectMeta{BodyType: "test"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if opts.sql != nil {
		settings, err := acc.StorageBackends().ResolveNewSpaceStorageBackend(ctx, "", false)
		if err != nil {
			t.Fatal(err)
		}
		placement := &account_settings.BlockStorePlacement{BlockStoreId: ref.GetBlockStoreId(), StorageBackendId: settings}
		if err := acc.StorageBackends().PlaceBlockStore(ctx, placement); err != nil {
			t.Fatal(err)
		}
	}
	f.ref = ref
	return f
}

// boot builds the testbed with the engine and local provider factories, on
// the storage opts select, starts the local provider and loads the account.
// A fixture on a device boots again on the same device after a power cut.
func (f *adapterFixture) boot(t *testing.T) sobject.SharedObjectProvider {
	// Select the storage: a device that can lose power, or memory that
	// frees at once when asked.
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var tbOpts []testbed.Option
	storeConf := &store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: "1ns"}
	switch {
	case f.opts.dev != nil:
		f.bootDev = newBootDevice(f.opts.dev)
		f.bootDev.flushDelay = f.opts.flushDelay
		tbOpts = append(tbOpts, testbed.WithStorages(newDeviceStorage("default", f.bootDev, storeConf)))
	case f.opts.frees:
		tbOpts = append(tbOpts, testbed.WithStorages(storage_inmem.NewInmemStorageWithStoreConfig("default", storeConf)))
	}
	tb, err := testbed.Default(ctx, tbOpts...)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	opTypes := space_world.OpTypes{Lookup: world_mock.LookupMockOp}
	if f.opts.opTypes != nil {
		opTypes = *f.opts.opTypes
	}
	tb.StaticResolver.AddFactory(space_world.NewEngineFactory(tb.Bus, opTypes))
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))

	// Start the local provider and load the account.
	_, provRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId:          "local",
		PeerId:              tb.Volume.GetPeerID().String(),
		CheckpointCountOnly: f.opts.countOnly,
		CheckpointDeadline:  f.opts.deadline,
	}), nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	provAcc, provAccRel, err := provider.ExCreateProviderAccount(ctx, tb.Bus, "local", "test-account", false, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(provAccRel)
	soProv, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	f.tb, f.acc = tb, provAcc.(*provider_local.ProviderAccount)
	f.volume = f.acc.GetVolume()
	f.halt = func() {
		provAccRel()
		provRef.Release()
		cancel()
		tb.Release()
	}
	return soProv
}

// powerCut stops the booted stack as a power loss does, then boots it again
// on what the device kept: the boot's device handle refuses every later
// call, as a process that lost power makes none, the device keeps a state
// that loss allows, chosen by seed, and the next boot opens it. The test
// releases its engine first. A fixture not on a device cannot lose power.
func (f *adapterFixture) powerCut(t *testing.T, seed uint64) {
	t.Helper()
	if f.opts.dev == nil {
		t.Fatal("the fixture is not on a device")
	}
	f.bootDev.end()
	f.halt()
	f.opts.dev.PowerLoss(mrand.New(mrand.NewPCG(seed, 0))) //nolint:gosec
	f.boot(t)
}

// start starts the engine controller and returns its engine.
func (f *adapterFixture) start(t *testing.T) (*world.BusEngine, directive.Reference) {
	t.Helper()
	conf := space_world.NewConfig(f.engineID, f.ref)
	if f.frees {
		// The Volume frees at once, so a reader's replaced head is pinned
		// at once, as the production pin delay stays below the grace.
		conf.ReaderPinDelay = "0s"
	}
	conf.MaxPendingBytes = f.maxPending
	eng, ref, err := world.StartEngine(t.Context(), f.tb.Bus, conf, nil)
	if err != nil {
		t.Fatal(err)
	}
	return eng, ref
}

// remount retires the engine eng served, then starts the Space World engine
// again, so no read or write after the remount reaches the released engine.
// Starting before the retire would let the bus keep the same controller.
func (f *adapterFixture) remount(ctx context.Context, t *testing.T, eng world.Engine, ref directive.Reference) (*world.BusEngine, directive.Reference) {
	t.Helper()
	f.retire(ctx, t, eng, ref)
	return f.start(t)
}

// retire releases ref and waits for the engine eng served to retire. The
// retire is prompt: the engine ends its open transactions as superseded.
func (f *adapterFixture) retire(ctx context.Context, t *testing.T, eng world.Engine, ref directive.Reference) {
	t.Helper()
	var served *space_world.Engine
	if err := world.AccessEngine(ctx, eng, func(_ context.Context, eng world.Engine) error {
		served = eng.(*space_world.Engine)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ref.Release()
	if _, err := served.WaitSeqno(ctx, math.MaxUint64); !world.IsSuperseded(err) {
		t.Fatalf("waiting for the released engine to retire: %v", err)
	}
}

// space returns the Space's SharedObject.
func (f *adapterFixture) space(t *testing.T) sobject.SharedObject {
	t.Helper()
	so, ref, err := sobject.ExMountSharedObject(t.Context(), f.tb.Bus, f.ref, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	return so
}

// hasObjects reports an error unless eng reads every key.
func hasObjects(ctx context.Context, eng world.Engine, keys ...string) error {
	tx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	for _, key := range keys {
		obj, found, err := tx.GetObject(ctx, key)
		world.ReleaseObjectState(obj)
		if err != nil || !found {
			return errors.Errorf("object %s: found %v, %v", key, found, err)
		}
	}
	return nil
}

// waitBackfilled waits for a backfill outcome that covers the World the
// replay base root holds, the installed checkpoint's, or that reaches the
// head's seqno, whichever comes first, and fails unless it covers the
// checkpoint World whole. A copy at each head reaches the head's seqno without
// covering the checkpoint World while the head is above the checkpoint, so it
// fails here rather than waiting out the context.
func waitBackfilled(ctx context.Context, t *testing.T, eng *space_world.Engine, store block.StoreOps) {
	t.Helper()
	_, seqno, err := eng.GetHead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var base *block.BlockRef
	state, err := eng.GetBackfillState().WaitValueWithValidator(ctx, func(state *space_world.BackfillState) (bool, error) {
		if state == nil {
			return false, nil
		}
		base, err = store.GetRoot(ctx, space_world.RootReplayBase)
		return err != nil || state.GetRoot().EqualsRef(base) || state.GetSeqno() >= seqno, err
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !state.GetRoot().EqualsRef(base) || !state.IsComplete() {
		t.Fatalf("backfill covered %v at seqno %d with %d holes, want the checkpoint World %v whole", state.GetRoot(), state.GetSeqno(), state.GetHoles(), base)
	}
}

// backfillHolds reports whether the backfill root holds root.
func backfillHolds(ctx context.Context, t *testing.T, store block.StoreOps, root *block.BlockRef) bool {
	t.Helper()
	ref, err := store.GetRoot(ctx, space_world.RootBackfill)
	if err != nil {
		t.Fatal(err)
	}
	if ref.GetEmpty() {
		return false
	}
	data, found, err := store.GetBlock(ctx, ref)
	if err != nil || !found {
		t.Fatalf("backfill root block: %v, %v", found, err)
	}
	held := &space_world.HeldRoots{}
	if err := held.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(held.GetRoots(), root.EqualsRef)
}

// TestAdapterRunThrough serves a Space World through its adapter on the
// local provider. The World engine suite runs through the bus. Concurrent
// writers pipeline and each reads its own write after its commit. The owner
// checkpoints its stable history, moving the replay base root and releasing
// the checkpoint root. A remounted engine reads every object.
func TestAdapterRunThrough(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		runAdapterThrough(t, newAdapterFixture(t))
	})
	t.Run("frees", func(t *testing.T) {
		f := newAdapterFixtureOn(t, fixtureOpts{frees: true})
		runAdapterThrough(t, f)
		if f.freed == 0 {
			t.Fatal("the collections freed nothing, so the run-through checked no hold")
		}
	})
	t.Run("frees-overflow", func(t *testing.T) {
		f := newAdapterFixtureOn(t, fixtureOpts{frees: true, maxPending: 4096})
		runAdapterThrough(t, f)
		if f.freed == 0 {
			t.Fatal("the collections freed nothing, so the run-through checked no hold")
		}
	})
	t.Run("settle-after-run-ends", runSettleAfterRunEnds)
	t.Run("plugin-op", runPluginOpThrough)
	t.Run("plugin-op-waiting-write", runPluginOpWaitingWrite)
	t.Run("plugin-op-approval", runPluginOpApproval)
	t.Run("plugin-op-deadline", runPluginOpDeadline)
	t.Run("plugin-op-restart-wait", runPluginOpRestartWait)
	t.Run("plugin-op-late-wait", runPluginOpLateWait)
	t.Run("sql-primary", func(t *testing.T) {
		location, creds := sqlTestLocation(t)
		runAdapterThrough(t, newAdapterFixtureOn(t, fixtureOpts{sql: location, creds: creds}))
	})

	// A local commit stores no block over 1x and 10x objects, as the Phase 4
	// path walk says: its one Volume write is the SharedObject's state, and
	// the World's pages wait in memory for the next stored World.
	t.Run("payload-handlers", runPayloadHandlers)
	t.Run("scaling", func(t *testing.T) {
		small, large := measureAdapterCommit(t, 20), measureAdapterCommit(t, 200)
		t.Logf("a local commit stored %d blocks over 1x objects and %d over 10x", small, large)
		if small != 0 || large != 0 {
			t.Fatalf("a local commit stored %d blocks over 1x objects and %d over 10x, want none", small, large)
		}

		// A remount applies only the operations past the saved replay
		// cursor, whatever stands above the checkpoint. The cursor
		// falls at most 64 operations behind, and a save in flight at
		// the remount at most 64 more. Each operation resolves the
		// mock type twice, to run and for its payloads.
		small, large = measureRemountReplay(t, 40), measureRemountReplay(t, 300)
		t.Logf("a remount resolved the mock type %d times over 40 operations above the checkpoint and %d over 300", small, large)
		if small > 256 || large > 256 {
			t.Fatalf("a remount resolved the mock type %d times over 40 operations above the checkpoint and %d over 300, want at most 256", small, large)
		}
	})
}

// payloadMockOp is a mock World operation that declares payload roots derived
// from its object key: the first, and the second too once extra is set, as a
// new build of its handler would, under the version in version.
type payloadMockOp struct {
	*world_mock.MockWorldOp
	// extra is set when the handler declares the second root.
	extra *atomic.Bool
	// version is the handler's PayloadRefsVersion.
	version *atomic.Uint32
}

// PayloadRefsVersion identifies what GetPayloadRefs returns.
func (o *payloadMockOp) PayloadRefsVersion() uint32 {
	return o.version.Load()
}

// GetPayloadRefs returns the operation's payload roots.
func (o *payloadMockOp) GetPayloadRefs() []*block.BlockRef {
	refs := []*block.BlockRef{payloadRef("first " + o.GetObjectKey())}
	if o.extra.Load() {
		refs = append(refs, payloadRef("second "+o.GetObjectKey()))
	}
	return refs
}

// payloadRef returns the ref of the payload block holding data.
func payloadRef(data string) *block.BlockRef {
	ref, err := block.BuildBlockRef([]byte(data), nil)
	if err != nil {
		panic(err)
	}
	return ref
}

// runPayloadHandlers checks invariant 6 of the payload hold: after a remount,
// the payloads root holds every root the registered handlers declare for every
// operation above the checkpoint. A remount with the saved cursor, which
// reuses its roots under the same handler version, holds the same roots as one
// with the cursor removed, and a remount after the handler changed to declare
// one more root under a bumped version holds that root, although the cursor
// recorded the old handler's roots. Each remount starts from an empty payloads
// root, so only what the remount held counts.
func runPayloadHandlers(t *testing.T) {
	// Serve the operations through a handler whose roots and identity the
	// test switches.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	var extra atomic.Bool
	var version atomic.Uint32
	version.Store(1)
	newOp := func(key string) *payloadMockOp {
		return &payloadMockOp{MockWorldOp: world_mock.NewMockWorldOp(key, "payload"), extra: &extra, version: &version}
	}
	f := newAdapterFixtureOn(t, fixtureOpts{opTypes: &space_world.OpTypes{
		Lookup: func(ctx context.Context, opTypeID string) (world.Operation, error) {
			if opTypeID == world_mock.MockWorldOpTypeID {
				return newOp(""), nil
			}
			return world_mock.LookupMockOp(ctx, opTypeID)
		},
	}})
	eng, engRef := f.start(t)
	so := f.space(t)
	store := so.GetBlockStore()
	addDevice(t, so)

	// Store both payloads of each operation, then write more operations
	// than a cursor save covers. The silent device keeps those operations
	// above the checkpoint.
	const n = 70
	keys := make([]string, n)
	var entries []*block.PutBatchEntry
	for i := range n {
		keys[i] = "payload-op-" + strconv.Itoa(i)
		for _, data := range []string{"first " + keys[i], "second " + keys[i]} {
			entries = append(entries, &block.PutBatchEntry{Ref: payloadRef(data), Data: []byte(data), RefsKnown: true})
		}
	}
	if err := store.SetRoots(ctx, entries, nil); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			_, _, err = ws.ApplyWorldOp(ctx, newOp(key), "")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	waitCursor := func(step string) {
		t.Helper()
		for {
			cursor, err := space_world.ReadSavedCursor(ctx, so)
			if err != nil {
				t.Fatal(err)
			}
			outcomes := cursor.GetOutcomes()
			if len(outcomes) != 0 && outcomes[len(outcomes)-1].GetPayloadHandlers().GetTxVersion() != 0 {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("no replay cursor saved %s", step)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitCursor("after the writes")

	// remount empties the payloads root, calls setCursor if set to change
	// the saved cursor, remounts, and returns the payloads root's roots once
	// the last object reads.
	remount := func(setCursor func() error) map[string]struct{} {
		t.Helper()
		var served *space_world.Engine
		if err := world.AccessEngine(ctx, eng, func(_ context.Context, eng world.Engine) error {
			served = eng.(*space_world.Engine)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		engRef.Release()
		if _, err := served.WaitSeqno(ctx, math.MaxUint64); !world.IsSuperseded(err) {
			t.Fatalf("waiting for the released engine to retire: %v", err)
		}
		held, err := store.GetRoot(ctx, space_world.RootReplayPayloads)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetRoots(ctx, nil, []block.NamedRoot{{Name: space_world.RootReplayPayloads, Previous: held}}); err != nil {
			t.Fatal(err)
		}
		if setCursor != nil {
			if err := setCursor(); err != nil {
				t.Fatal(err)
			}
		}
		eng, engRef = f.start(t)
		waitObjects(ctx, t, eng, keys[n-1])
		return heldRoots(ctx, t, store, space_world.RootReplayPayloads)
	}
	requireHeld := func(step string, held map[string]struct{}, second bool) {
		t.Helper()
		for _, key := range keys {
			want := []string{"first " + key}
			if second {
				want = append(want, "second "+key)
			}
			for _, data := range want {
				if _, ok := held[payloadRef(data).MarshalString()]; !ok {
					t.Fatalf("%s: the payloads root does not hold %q", step, data)
				}
			}
		}
	}

	requireSame := func(step string, want, got map[string]struct{}) {
		t.Helper()
		if len(want) != len(got) {
			t.Fatalf("%s: a remount held %d roots, the first %d", step, len(got), len(want))
		}
		for key := range want {
			if _, ok := got[key]; !ok {
				t.Fatalf("%s: a remount did not hold a root the first held", step)
			}
		}
	}

	// The same handlers hold the same roots with the cursor and without it.
	withCursor := remount(nil)
	requireHeld("with the cursor", withCursor, false)
	requireSame("without the cursor", withCursor, remount(func() error {
		return space_world.DeleteSavedCursor(ctx, so)
	}))

	// A cursor an older build saved, whose handlers lack the transaction
	// rules' version, holds the same roots after the upgrade, by resolving
	// its outcomes again once: a handler that declares one more root under
	// the same version holds it, which the reused roots of a current cursor
	// would not. The current cursor is then put back.
	waitCursor("after the remount")
	current, err := space_world.ReadSavedCursor(ctx, so)
	if err != nil {
		t.Fatal(err)
	}
	legacy := current.CloneVT()
	for _, outcome := range legacy.GetOutcomes() {
		if outcome.GetPayloadHandlers().GetTxVersion() == 0 {
			t.Fatal("a saved outcome records no transaction rules version")
		}
		outcome.GetPayloadHandlers().TxVersion = 0
	}
	writeLegacy := func() error { return space_world.WriteSavedCursor(ctx, so, legacy) }
	requireSame("after the upgrade", withCursor, remount(writeLegacy))
	extra.Store(true)
	requireHeld("after the upgrade resolved again", remount(writeLegacy), true)
	extra.Store(false)
	requireSame("with the current cursor put back", withCursor, remount(func() error {
		return space_world.WriteSavedCursor(ctx, so, current)
	}))

	// A handler that declares one more root under a bumped version holds it
	// although the cursor recorded the old handler's roots.
	extra.Store(true)
	version.Store(2)
	requireHeld("after the handler changed", remount(nil), true)
	engRef.Release()
}

// heldRoots returns the roots the HeldRoots chain under the root name holds,
// by key.
func heldRoots(ctx context.Context, t *testing.T, store block.StoreOps, name string) map[string]struct{} {
	t.Helper()
	out := make(map[string]struct{})
	ref, err := store.GetRoot(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	for !ref.GetEmpty() {
		data, found, err := store.GetBlock(ctx, ref)
		if err != nil || !found {
			t.Fatalf("reading the held roots block: %v, %v", found, err)
		}
		held := &space_world.HeldRoots{}
		if err := held.UnmarshalVT(data); err != nil {
			t.Fatal(err)
		}
		for _, root := range held.GetRoots() {
			out[root.MarshalString()] = struct{}{}
		}
		ref = held.GetPrev()
	}
	return out
}

// measureRemountReplay writes n World operations to a Space whose stable
// point a silent device holds, so all n stay above the checkpoint, then
// remounts the Space World and returns how many times replay resolved the
// mock World operation type before the remounted engine read the last object.
func measureRemountReplay(t *testing.T, n int) uint64 {
	// Count the mock World operations the Space's lookup resolves.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	var ran atomic.Uint64
	f := newAdapterFixtureOn(t, fixtureOpts{opTypes: &space_world.OpTypes{
		Lookup: func(ctx context.Context, opTypeID string) (world.Operation, error) {
			if opTypeID == world_mock.MockWorldOpTypeID {
				ran.Add(1)
			}
			return world_mock.LookupMockOp(ctx, opTypeID)
		},
	}})
	eng, engRef := f.start(t)
	addDevice(t, f.space(t))

	// Write n operations, each creating an object and running the mock
	// World operation on it.
	for i := range n {
		key := "replay-" + strconv.Itoa(i)
		err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			_, _, err = ws.ApplyWorldOp(ctx, world_mock.NewMockWorldOp(key, "replay"), "")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Remount and count what replay runs to reach the last object.
	last := "replay-" + strconv.Itoa(n-1)
	ran.Store(0)
	eng, engRef = f.remount(ctx, t, eng, engRef)
	defer engRef.Release()
	waitObjects(ctx, t, eng, last)
	return ran.Load()
}

// measureAdapterCommit starts a Space World with n objects and returns the
// blocks the account Volume stored during one more local commit.
func measureAdapterCommit(t *testing.T, n int) uint64 {
	// Start the engine and write the objects, fifty per transaction.
	t.Helper()
	// The Space checkpoints by count only: the writes and the probe stay
	// under sobject.MinCheckpointOperations, so no checkpoint stores the
	// World inside the measured commit however long the writes take.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{countOnly: true})
	_, engRef := f.start(t)
	defer engRef.Release()
	busEngine := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	create := func(keys ...string) {
		t.Helper()
		err := world.ExecTransaction(ctx, busEngine, true, func(ctx context.Context, ws world.WorldState) error {
			for _, key := range keys {
				obj, err := ws.CreateObject(ctx, key, nil)
				world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < n; i += 50 {
		var keys []string
		for j := i; j < min(i+50, n); j++ {
			keys = append(keys, "object-"+strconv.Itoa(j))
		}
		create(keys...)
	}

	// Wait for the Space's first replay cursor, which the adapter saves in
	// the background once the World has a root: its World root and cursor
	// root are a one-time write per Space, not part of a commit. The record
	// lands after both.
	so := f.space(t)
	for {
		cursor, err := space_world.ReadSavedCursor(ctx, so)
		if err != nil {
			t.Fatal(err)
		}
		if cursor != nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no replay cursor saved after the writes")
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Count the blocks the Volume stores during one more commit.
	stored := func() uint64 {
		var blocks uint64
		for _, put := range f.volume.(volume.FlowReporter).GetFlows().Puts {
			blocks += put.Blocks
		}
		return blocks
	}
	before := stored()
	create("probe")
	if err := hasObjects(ctx, busEngine, "probe"); err != nil {
		t.Fatal(err)
	}
	delta := stored() - before

	// The count sees this Space's writes: enough commits for a checkpoint
	// store the checkpoint's World.
	for i := range sobject.MinCheckpointOperations {
		create("checkpoint-" + strconv.Itoa(i))
	}
	for stored() == before+delta {
		if ctx.Err() != nil {
			t.Fatal("the checkpoint stored no block the Volume counted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return delta
}

// runSettleAfterRunEnds ends the adapter's run while a signed write waits
// inside its state write and the mount stays up, as when the bus runs the
// engine again after a run failed. The write ends unknown, and its
// QueueOperation then fails with the run's ctx, storing nothing. No reload
// follows, so only the next adapter on the same mount can settle it, and it
// must answer by absence instead of waiting for a mount that never comes.
func runSettleAfterRunEnds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()
	_ = f.space(t)
	create := func(eng world.Engine, key string) error {
		return world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(obj)
			return err
		})
	}
	if err := create(eng, "base"); err != nil {
		t.Fatal(err)
	}
	var served *space_world.Engine
	if err := world.AccessEngine(ctx, eng, func(_ context.Context, eng world.Engine) error {
		served = eng.(*space_world.Engine)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Hold the store's writer, so the next write signs its operation and then
	// waits inside its state write.
	storeID := provider_local.SobjectObjectStoreID("local", "test-account")
	objs, _, objsRef, err := volume.ExBuildObjectStoreAPI(ctx, f.tb.Bus, false, storeID, f.volume.GetID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer objsRef.Release()
	writer, err := objs.GetObjectStore().NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			writer.Discard()
		}
	}
	defer release()
	done := make(chan error, 1)
	go func() { done <- create(eng, "held") }()
	hash, err := space_world.WaitSigned(ctx, served)
	if err != nil {
		t.Fatal(err)
	}

	// End the run with the mount up: the write ends unknown under its hash,
	// returning while the writer is still held. The local call writes nothing
	// after it returns, so it cannot have stored the write.
	f.retire(ctx, t, eng, engRef)
	var unknown *world.DurabilityUnknownError
	if err := <-done; !errors.As(err, &unknown) || !bytes.Equal(unknown.OpHash, hash) {
		t.Fatalf("the write in flight at the run's end returned %v, want a durability unknown with its hash", err)
	}

	// Release the writer before the next adapter starts: its replay pins the
	// World root its saved cursor names, and the pin takes the writer.
	release()
	eng, engRef = f.start(t)

	// The next adapter on the same mount answers by absence.
	_, applied, err := served.WaitSettled(ctx, unknown.OpHash)
	if err != nil {
		t.Fatalf("settling the write the run's end left unknown: %v", err)
	}
	if applied {
		t.Fatal("the write settled as applied, but its state write never took the store's writer")
	}
	if err := world.AccessEngine(ctx, eng, func(ctx context.Context, eng world.Engine) error {
		return lacksObject(ctx, eng, "held")
	}); err != nil {
		t.Fatal(err)
	}
	if err := create(eng, "after"); err != nil {
		t.Fatalf("writing after the settle: %v", err)
	}
}

// runAdapterThrough walks the adapter run-through on f.
func runAdapterThrough(t *testing.T, f *adapterFixture) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	eng, engRef := f.start(t)

	// The World engine suite passes through the bus.
	busEngine := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	if err := world_mock.TestWorldEngine(ctx, f.tb.Logger, busEngine); err != nil {
		t.Fatal(err)
	}
	f.collect(t)

	// Backfill copies the installed checkpoint's World and the retained
	// roots and holds them. A retained root holds the head the root
	// references.
	store := f.space(t).GetBlockStore()
	var se *space_world.Engine
	var retained *block.BlockRef
	err := world.AccessEngine(ctx, busEngine, func(ctx context.Context, eng world.Engine) error {
		// Turn backfill on and wait for its first outcome.
		se = eng.(*space_world.Engine)
		if err := se.SetBackfill(ctx, true); err != nil {
			return err
		}
		_, err := se.GetBackfillState().WaitValueWithValidator(ctx, func(state *space_world.BackfillState) (bool, error) {
			return state.IsComplete(), nil
		}, nil)
		if err != nil {
			return err
		}

		// Retain the head, commit past it, and wait for a copy that holds it.
		head, _, err := se.GetHead(ctx)
		if err != nil {
			return err
		}
		if err := se.SetRetainedRoot(ctx, "export", head); err != nil {
			return err
		}
		retained = head
		tx, err := eng.NewTransaction(ctx, true)
		if err != nil {
			return err
		}
		obj, err := tx.CreateObject(ctx, "backfill-object", nil)
		world.ReleaseObjectState(obj)
		if err == nil {
			err = tx.Commit(ctx)
		}
		tx.Discard()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for !backfillHolds(ctx, t, store, retained) {
		if ctx.Err() != nil {
			t.Fatal("backfill never held the retained root")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A reader holds a snapshot across the writes and the checkpoint below.
	snapshot, err := busEngine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Discard()

	// Concurrent writers each commit and read their own write, and together
	// pass the checkpoint threshold.
	var wg sync.WaitGroup
	errs := make(chan error, sobject.MinCheckpointOperations)
	for i := range sobject.MinCheckpointOperations {
		wg.Go(func() {
			key := "pipe-" + strconv.Itoa(i)
			err := world.ExecTransaction(ctx, busEngine, true, func(ctx context.Context, ws world.WorldState) error {
				obj, err := ws.CreateObject(ctx, key, nil)
				world.ReleaseObjectState(obj)
				return err
			})
			if err == nil {
				err = hasObjects(ctx, busEngine, key)
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	// The owner checkpoints its stable history and trims the operation set.
	so := f.space(t)
	ctr, rel, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	_, err = ctr.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		if snap == nil {
			return false, nil
		}
		checkpoint, err := snap.GetCheckpoint(ctx)
		if err != nil {
			return false, err
		}
		set, err := snap.GetOperationSet(ctx)
		if err != nil {
			return false, err
		}
		return checkpoint.GetHeight() > 0 && set.Len() < sobject.MinCheckpointOperations, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// A collection frees nothing a held root, a kept World or the reader's
	// snapshot reaches: the reader still reads every object its snapshot
	// holds.
	f.collect(t)
	for _, key := range []string{"backfill-object"} {
		obj, found, err := snapshot.GetObject(ctx, key)
		world.ReleaseObjectState(obj)
		if err != nil || !found {
			t.Fatalf("snapshot read of %s after the checkpoint: %v, %v", key, found, err)
		}
	}
	iter := snapshot.IterateObjects(ctx, "", false)
	for iter.Next() {
	}
	err = iter.Err()
	iter.Close()
	if err != nil {
		t.Fatalf("snapshot listing after the checkpoint: %v", err)
	}

	// The replay base holds the checkpoint's World, and once the checkpoint
	// is installed the checkpoint root no longer holds that World.
	heldByCheckpoint := func(world *block.BlockRef) bool {
		ref, err := store.GetRoot(ctx, space_world.RootCheckpoint)
		if err != nil {
			t.Fatal(err)
		}
		if ref.GetEmpty() {
			return false
		}
		data, found, err := store.GetBlock(ctx, ref)
		if err != nil || !found {
			t.Fatalf("checkpoint root block: %v, %v", found, err)
		}
		held := &space_world.HeldRoots{}
		if err := held.UnmarshalVT(data); err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(held.GetRoots(), world.EqualsRef)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		base, err := store.GetRoot(ctx, space_world.RootReplayBase)
		if err != nil {
			t.Fatal(err)
		}
		pending := heldByCheckpoint(base)
		if !base.GetEmpty() && !pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replay base %v and checkpoint %v roots after the checkpoint", base, pending)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A commit above the checkpoint leaves backfill on the checkpoint's
	// World: it copies at checkpoints, not at each head.
	if err := world.ExecTransaction(ctx, busEngine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "above-checkpoint", nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	waitBackfilled(ctx, t, se, store)

	// A remount ends the reader still open as superseded rather than with a
	// missing block, and both a new engine and the bus engine the reader
	// came from read every object after a collection.
	f.collect(t)
	eng, engRef = f.remount(ctx, t, eng, engRef)
	defer engRef.Release()
	f.collect(t)
	obj, _, err := snapshot.GetObject(ctx, "test-object")
	world.ReleaseObjectState(obj)
	if !world.IsSuperseded(err) {
		t.Fatalf("reader read across the remount = %v, want superseded", err)
	}
	keys := []string{"test-object", "backfill-object", "above-checkpoint", "pipe-0", "pipe-" + strconv.Itoa(sobject.MinCheckpointOperations-1)}
	for _, eng := range []world.Engine{eng, busEngine} {
		if err := world.AccessEngine(ctx, eng, func(ctx context.Context, eng world.Engine) error {
			return hasObjects(ctx, eng, keys...)
		}); err != nil {
			t.Fatal(err)
		}
	}

	// The collections across the checkpoint advance and the remount freed
	// nothing backfill holds: on the remounted engine, whose choice stays on,
	// a recheck that trusts no proof finds every block of the checkpoint
	// World and the retained root.
	if err := world.AccessEngine(ctx, eng, func(ctx context.Context, eng world.Engine) error {
		se = eng.(*space_world.Engine)
		_, err := se.GetBackfill().WaitValueWithValidator(ctx, func(on bool) (bool, error) { return on, nil }, nil)
		if err != nil {
			return err
		}
		return se.RecheckBackfill(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	waitBackfilled(ctx, t, se, store)
	if !backfillHolds(ctx, t, store, retained) {
		t.Fatal("backfill dropped the retained root across the remount")
	}

	// Turning it off clears its state and releases what it held.
	if err := se.SetBackfill(ctx, false); err != nil {
		t.Fatal(err)
	}
	if state := se.GetBackfillState().GetValue(); state != nil {
		t.Fatalf("backfill state after turning it off: %v", state)
	}
	for name, want := range map[string]bool{space_world.RootRetained: true, space_world.RootBackfill: false} {
		ref, err := store.GetRoot(ctx, name)
		if err != nil || ref.GetEmpty() == want {
			t.Fatalf("root %s = %v, %v; want held %v", name, ref, err, want)
		}
	}
	if f.frees {
		deleteSpace(ctx, t, f, se, engRef)
	}
}

// deleteSpace deletes f's Space beside a second Space on the account, and
// checks that a collection frees the deleted Space's blocks and keeps every
// object of the other. served is the engine engRef holds. The collection
// waits for it to retire, since until then its replay may hold the Space's
// blocks.
func deleteSpace(ctx context.Context, t *testing.T, f *adapterFixture, served *space_world.Engine, engRef directive.Reference) {
	// Write an object to a second Space.
	t.Helper()
	other, err := f.acc.CreateSharedObject(ctx, "other-space", &sobject.SharedObjectMeta{BodyType: "test"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	otherEng, otherRef, err := world.StartEngine(ctx, f.tb.Bus, space_world.NewConfig("other-space-world", other), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer otherRef.Release()
	if err := world.ExecTransaction(ctx, otherEng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "other-object", nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Delete the first Space and collect.
	base, err := f.space(t).GetBlockStore().GetRoot(ctx, space_world.RootReplayBase)
	if err != nil || base.GetEmpty() {
		t.Fatalf("replay base before the deletion: %v, %v", base, err)
	}
	engRef.Release()
	if _, err := served.WaitSeqno(ctx, math.MaxUint64); !world.IsSuperseded(err) {
		t.Fatalf("waiting for the released engine to retire: %v", err)
	}
	if err := f.acc.DeleteSharedObject(ctx, f.ref.GetProviderResourceRef().GetId()); err != nil {
		t.Fatal(err)
	}

	// Collect until the deleted Space's World is gone. A release the delete
	// starts can reach the down log after it returns, and so after the first
	// pass: across 600 stressed runs it landed within about 30 ms. The bound
	// fails a root that stays held.
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.collect(t)
		found, err := f.volume.GetBlockExists(ctx, base)
		if err == nil && !found {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("the deleted Space's World root after its collections: %v, %v; %s", found, err, f.collectReport(ctx))
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The other Space reads its object after a remount.
	otherRef.Release()
	otherEng, otherRef, err = world.StartEngine(ctx, f.tb.Bus, space_world.NewConfig("other-space-world", other), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer otherRef.Release()
	if err := world.AccessEngine(ctx, otherEng, func(ctx context.Context, eng world.Engine) error {
		return hasObjects(ctx, eng, "other-object")
	}); err != nil {
		t.Fatal(err)
	}
}

// bootDevice is one boot's handle on a device that outlives it. After end,
// every call fails as on a crashed device, so a straggling call from the
// stopped boot never reaches the image the next boot opens.
type bootDevice struct {
	// mem is the device.
	mem *device.Memory
	// flushDelay is how long each flush takes.
	flushDelay time.Duration
	// mtx makes end wait for the calls in flight. Calls hold it shared.
	mtx sync.RWMutex
	// ended is set once the boot lost power. Guarded by mtx.
	ended bool
	// cutOnce closes cut.
	cutOnce sync.Once
	// cut is closed once a call found the device crashed, the instant
	// power was lost. Nothing the boot does after it is observable.
	cut chan struct{}
}

// newBootDevice constructs a boot's handle on mem.
func newBootDevice(mem *device.Memory) *bootDevice {
	return &bootDevice{mem: mem, cut: make(chan struct{})}
}

// isCut reports whether the boot already lost power.
func (d *bootDevice) isCut() bool {
	select {
	case <-d.cut:
		return true
	default:
		return false
	}
}

// end refuses every later call, once the calls in flight return.
func (d *bootDevice) end() {
	d.mtx.Lock()
	d.ended = true
	d.mtx.Unlock()
}

// call runs fn on the device unless the boot ended.
func (d *bootDevice) call(fn func() error) error {
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	if d.ended {
		return device.ErrCrashed
	}
	err := fn()
	if errors.Is(err, device.ErrCrashed) {
		d.cutOnce.Do(func() { close(d.cut) })
	}
	return err
}

// Write applies writes in order and flushes when flush is set.
func (d *bootDevice) Write(ctx context.Context, writes []device.Write, flush bool) error {
	if flush && d.flushDelay != 0 {
		time.Sleep(d.flushDelay)
	}
	return d.call(func() error { return d.mem.Write(ctx, writes, flush) })
}

// Read fills every read.
func (d *bootDevice) Read(ctx context.Context, reads []device.Read) error {
	return d.call(func() error { return d.mem.Read(ctx, reads) })
}

// Truncate sets a file's length.
func (d *bootDevice) Truncate(ctx context.Context, name string, size int64) error {
	return d.call(func() error { return d.mem.Truncate(ctx, name, size) })
}

// Remove deletes files.
func (d *bootDevice) Remove(ctx context.Context, names []string) error {
	return d.call(func() error { return d.mem.Remove(ctx, names) })
}

// List returns every file.
func (d *bootDevice) List(ctx context.Context) ([]device.File, error) {
	var files []device.File
	err := d.call(func() error {
		var err error
		files, err = d.mem.List(ctx)
		return err
	})
	return files, err
}

// deviceVolumeControllerID identifies the device storage's volume controller.
const deviceVolumeControllerID = "spacewave/test/space-world/device-volume"

// deviceStorage keeps each Volume in its own s4db database on one boot's
// device, as the desktop's native storage keeps each in an s4db file, so a
// test can cut power under the stack and reopen what the device kept.
type deviceStorage struct {
	// id identifies the storage in LookupStorage.
	id string
	// dev is the boot's device.
	dev *bootDevice
	// storeConf configures each Volume's store.
	storeConf *store_kvtx.Config
	// mtx guards leases.
	mtx sync.Mutex
	// leases admit one open database per Volume, as the file lock does on
	// disk.
	leases map[string]*csync.Mutex
}

// newDeviceStorage constructs the storage registered as id on dev.
func newDeviceStorage(id string, dev *bootDevice, storeConf *store_kvtx.Config) *deviceStorage {
	return &deviceStorage{id: id, dev: dev, storeConf: storeConf, leases: make(map[string]*csync.Mutex)}
}

// GetStorageInfo returns StorageInfo.
func (s *deviceStorage) GetStorageInfo() *storage.StorageInfo {
	return &storage.StorageInfo{}
}

// AddFactories adds the storage's volume factory.
func (s *deviceStorage) AddFactories(b bus.Bus, sr *static.Resolver) {
	sr.AddFactory(&deviceVolumeFactory{b: b, s: s})
}

// BuildVolumeConfig creates the volume config for the volume id.
func (s *deviceStorage) BuildVolumeConfig(id string, base *volume_controller.Config) (config.Config, error) {
	return &deviceVolumeConfig{&storage_inmem.VolumeConfig{StorageId: s.id, StorageVolumeId: id, VolumeConfig: base}}, nil
}

// DeleteVolume removes the database of the volume id.
func (s *deviceStorage) DeleteVolume(id string) error {
	return s.dev.Remove(context.Background(), []string{deviceVolumeFile(id)})
}

// deviceVolumeFile is the device file of the volume id.
func deviceVolumeFile(id string) string {
	return strings.ReplaceAll(id, "/", "_") + ".s4db"
}

// openVolume leases the database of the volume id and opens the Volume on
// it. Closing the Volume closes the database and ends the lease.
func (s *deviceStorage) openVolume(ctx context.Context, id string) (volume.Volume, error) {
	// Lease the database so a restarted controller waits for the last open.
	s.mtx.Lock()
	lease := s.leases[id]
	if lease == nil {
		lease = &csync.Mutex{}
		s.leases[id] = lease
	}
	s.mtx.Unlock()
	release, err := lease.Lock(ctx)
	if err != nil {
		return nil, err
	}

	// Open the database, then the Volume, which owns it from here.
	keys, err := store_kvkey.NewKVKey(nil)
	if err != nil {
		release()
		return nil, err
	}
	db, err := s4db.OpenDevice(ctx, s.dev, deviceVolumeFile(id), s4db.Options{})
	if err != nil {
		release()
		return nil, err
	}
	closeFn := func() error {
		defer release()
		return db.Close()
	}
	return volume_kvtx.NewVolume(ctx, deviceVolumeControllerID, keys, db, s.storeConf, false, false, nil, closeFn)
}

// deviceVolumeConfig selects a Volume of a deviceStorage.
type deviceVolumeConfig struct {
	*storage_inmem.VolumeConfig
}

// GetConfigID returns the device storage's volume config ID.
func (c *deviceVolumeConfig) GetConfigID() string {
	return deviceVolumeControllerID
}

// EqualsConfig checks if the config is equal to another.
func (c *deviceVolumeConfig) EqualsConfig(other config.Config) bool {
	o, ok := other.(*deviceVolumeConfig)
	return ok && c.EqualVT(o.VolumeConfig)
}

// deviceVolumeFactory constructs the Volumes of one deviceStorage.
type deviceVolumeFactory struct {
	// b is the controller bus.
	b bus.Bus
	// s is the storage.
	s *deviceStorage
}

// GetConfigID returns the unique ID for the config.
func (f *deviceVolumeFactory) GetConfigID() string {
	return deviceVolumeControllerID
}

// GetControllerID returns the unique ID for the controller.
func (f *deviceVolumeFactory) GetControllerID() string {
	return deviceVolumeControllerID
}

// ConstructConfig constructs an instance of the controller configuration.
func (f *deviceVolumeFactory) ConstructConfig() config.Config {
	return &deviceVolumeConfig{&storage_inmem.VolumeConfig{}}
}

// Construct constructs the volume controller for conf.
func (f *deviceVolumeFactory) Construct(_ context.Context, conf config.Config, opts controller.ConstructOpts) (controller.Controller, error) {
	cc, ok := conf.(*deviceVolumeConfig)
	if !ok {
		return nil, errors.Errorf("expected config type %T, got %T", &deviceVolumeConfig{}, conf)
	}
	if err := cc.Validate(); err != nil {
		return nil, err
	}
	id := cc.GetStorageVolumeId()
	return volume_controller.NewController(
		opts.GetLogger(),
		cc.GetVolumeConfig(),
		f.b,
		controller.NewInfo(deviceVolumeControllerID, deviceVolumeVersion, "test device storage volume"),
		func(ctx context.Context, _ *logrus.Entry) (volume.Volume, error) {
			return f.s.openVolume(ctx, id)
		},
	), nil
}

// GetVersion returns the version of this controller.
func (f *deviceVolumeFactory) GetVersion() controller.Version {
	return deviceVolumeVersion
}

// deviceVolumeVersion is the device storage volume controller's version.
var deviceVolumeVersion = controller.MustParseVersion("0.0.1")
