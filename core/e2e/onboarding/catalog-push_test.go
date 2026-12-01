//go:build e2e

package onboarding_test

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/util/ulid"
	auth_method_password "github.com/s4wave/spacewave/auth/method/password"
	core_provider "github.com/s4wave/spacewave/core/provider"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// Debug lines the block store sync writes for each catalog change it applies.
const (
	// catalogPulledLine follows each SyncPull response.
	catalogPulledLine = "pulled packfile page"
	// catalogPushedPageLine follows each pushed catalog page applied.
	catalogPushedPageLine = "applied pushed catalog page"
	// catalogPackLine follows each pack the writer pushes.
	catalogPackLine = "pushed packfile"
)

// catalogPushWrites is how many Space writes each run replays.
const catalogPushWrites = 5

// TestCatalogPushReplay logs in to one account from two independent client
// stacks against the coordinator, mounts one Space on both, and replays a
// series of writes from the first on the second, with catalog_push on and
// then off. It counts the SyncPull requests, pushed catalog pages and packs
// each run took. With catalog_push on, the pushed pages cover every write, so
// the replay makes no SyncPull request.
func TestCatalogPushReplay(t *testing.T) {
	// Run the same replay with the flag on and off and compare the pulls.
	pulls := make(map[bool]int, 2)
	for _, push := range []bool{true, false} {
		t.Run("catalog-push="+strconv.FormatBool(push), func(t *testing.T) {
			pulls[push] = runCatalogPushReplay(t, push)
		})
	}
	if t.Failed() {
		return
	}
	if pulls[true] != 0 {
		t.Fatalf("replay with catalog_push pulled %d times", pulls[true])
	}
	if pulls[false] == 0 {
		t.Fatal("replay without catalog_push made no pull, so the check cannot tell the flag apart")
	}
}

// runCatalogPushReplay runs one replay with catalog_push set to push and
// returns the SyncPull requests the reader made during it.
func runCatalogPushReplay(t *testing.T, push bool) int {
	// Bound the replay.
	ctx, cancel := context.WithTimeout(env.ctx, 3*time.Minute)
	t.Cleanup(cancel)
	conf := &provider_spacewave.SyncConfig{CatalogPush: push}

	// Create the account on the writer's stack and give it what a Space needs.
	writer := newCatalogStack(ctx, t, conf)
	username := "catalog-" + ulid.NewULID()
	password := []byte("test-password-" + ulid.NewULID())
	entry, err := writer.provider.CreateSpacewaveAccountAndSession(ctx, username, password, "", writer.sessions)
	if err != nil {
		t.Fatal(err)
	}
	writerSess := writer.mount(ctx, t, entry)
	account := writerSess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	setTestSubscriptionStatus(t, account.GetAccountID(), "active")
	setTestEmailVerified(t, ctx, account.GetAccountID(), "catalog-"+ulid.NewULID()+"@example.com")
	account.BumpLocalEpoch()
	if _, err := waitForSubscriptionStatus(ctx, account, "active"); err != nil {
		t.Fatal(err)
	}

	// Create the Space and write its first settings.
	meta, err := space.NewSharedObjectMeta("Catalog push")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := account.CreateSharedObject(ctx, ulid.NewULID(), meta, "", "")
	if err != nil {
		t.Fatal(err)
	}
	writerWorld := writer.mountSpace(ctx, t, writerSess, ref)
	setCatalogIndexPath(ctx, t, writerWorld, 0)

	// Log in to the same account from the reader's stack, and wait for it to
	// replay the first write.
	reader := newCatalogStack(ctx, t, conf)
	readerSess := reader.mount(ctx, t, reader.login(ctx, t, username, password))
	readerWorld := reader.mountSpace(ctx, t, readerSess, ref)
	waitCatalogIndexPath(ctx, t, readerWorld, 0)

	// Replay each later write, counting from a settled reader.
	reader.counts.reset()
	writer.counts.reset()
	for i := 1; i <= catalogPushWrites; i++ {
		setCatalogIndexPath(ctx, t, writerWorld, i)
		waitCatalogIndexPath(ctx, t, readerWorld, i)
	}

	// Record the counts, from which the page bound is tuned.
	readerPulls := reader.counts.get(catalogPulledLine)
	t.Logf(
		"catalog_push=%v: %d writes, %d packs pushed by the writer; reader: %d SyncPull, %d pushed pages; writer: %d SyncPull, %d pushed pages",
		push, catalogPushWrites, writer.counts.get(catalogPackLine),
		readerPulls, reader.counts.get(catalogPushedPageLine),
		writer.counts.get(catalogPulledLine), writer.counts.get(catalogPushedPageLine),
	)
	return readerPulls
}

// setCatalogIndexPath writes Space settings whose index path names write i.
func setCatalogIndexPath(ctx context.Context, t *testing.T, ws world.WorldState, i int) {
	t.Helper()
	settings := &space_world.SpaceSettings{IndexPath: catalogIndexPath(i)}
	if _, _, err := space_world_ops.SetSpaceSettings(ctx, ws, "", "", settings, true, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// waitCatalogIndexPath waits on the World's sequence number until its Space
// settings name write i.
func waitCatalogIndexPath(ctx context.Context, t *testing.T, ws world.WorldState, i int) {
	t.Helper()
	want := catalogIndexPath(i)
	for {
		// Read the sequence number before the settings, so no commit is missed.
		seqno, err := ws.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		settings, _, err := space_world.LookupSpaceSettings(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		if settings.GetIndexPath() == want {
			return
		}

		// Wait for the next commit.
		if _, err := ws.WaitSeqno(ctx, seqno+1); err != nil {
			t.Fatalf("waiting for %s: %v", want, err)
		}
	}
}

// catalogIndexPath is the index path of write i.
func catalogIndexPath(i int) string {
	return "/catalog-" + strconv.Itoa(i)
}

// catalogStack is an independent client: its own volume, Session inventory,
// cloud provider with a sync config, and Space controllers, with a count of
// its block store sync's debug lines.
type catalogStack struct {
	// tb is the stack's testbed.
	tb *testbed.Testbed
	// sessions is the stack's Session inventory.
	sessions session.SessionController
	// provider is the stack's cloud provider.
	provider *provider_spacewave.Provider
	// counts counts the stack's debug lines.
	counts *lineCounts
}

// newCatalogStack builds a client stack against the coordinator whose cloud
// provider uses conf. Test cleanup releases it.
func newCatalogStack(ctx context.Context, t *testing.T, conf *provider_spacewave.SyncConfig) *catalogStack {
	t.Helper()

	// Build the testbed and count its block store sync's debug lines.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	counts := &lineCounts{counts: make(map[string]int)}
	tb.Logger.Logger.AddHook(counts)

	// Load the Session inventory, the cloud provider and the Space controllers.
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(provider_spacewave.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world.NewEngineFactory(tb.Bus, space_world.OpTypes{}))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	for _, c := range []config.Config{
		&session_controller.Config{VolumeId: tb.Volume.GetID()},
		&provider_spacewave.Config{Endpoint: env.cloudURL, AccountEndpoint: env.accountOrigin, Sync: conf},
		&space_sobject.Config{},
	} {
		_, ref, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ref.Release)
	}

	// Look up the provider and the Session inventory.
	prov, provRef, err := core_provider.ExLookupProvider(ctx, tb.Bus, "spacewave", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	sessions, sessionsRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessionsRef.Release)
	return &catalogStack{tb: tb, sessions: sessions, provider: prov.(*provider_spacewave.Provider), counts: counts}
}

// login logs in to the account with its username and password, as a second
// device does, and returns the new Session.
func (s *catalogStack) login(ctx context.Context, t *testing.T, username string, password []byte) *session.SessionListEntry {
	t.Helper()

	// Derive the entity key from the credentials.
	_, privKey, err := auth_method_password.BuildParametersWithUsernamePassword(username, password)
	if err != nil {
		t.Fatal(err)
	}
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		t.Fatal(err)
	}

	// Log in through the entity client.
	entityCli := provider_spacewave.NewEntityClientDirect(httpClient, env.cloudURL, provider_spacewave.DefaultSigningEnvPrefix, privKey, peerID)
	entry, err := s.provider.LoginExistingAccount(ctx, entityCli, privKey, peerID, username, "", s.sessions)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

// mount mounts the Session for the rest of the test.
func (s *catalogStack) mount(ctx context.Context, t *testing.T, entry *session.SessionListEntry) session.Session {
	t.Helper()
	sess, ref, err := session.ExMountSession(ctx, s.tb.Bus, entry.GetSessionRef(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	return sess
}

// mountSpace mounts the Space ref names through the Session and returns its
// World.
func (s *catalogStack) mountSpace(ctx context.Context, t *testing.T, sess session.Session, ref *sobject.SharedObjectRef) world.WorldState {
	t.Helper()
	mounted, release, err := space.ExMountSpaceSoBody(ctx, sess.GetBus(), ref, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release.Release)
	return world.NewEngineWorldState(mounted.GetSharedObjectBody().GetWorldEngine(), true)
}

// lineCounts is a logrus hook that counts the entries of each counted message.
type lineCounts struct {
	// mtx guards counts.
	mtx sync.Mutex
	// counts holds the entries of each message since the last reset.
	counts map[string]int
}

// Levels returns the levels the hook sees.
func (c *lineCounts) Levels() []logrus.Level {
	return []logrus.Level{logrus.DebugLevel}
}

// Fire counts the entry when its message is counted.
func (c *lineCounts) Fire(e *logrus.Entry) error {
	switch e.Message {
	case catalogPulledLine, catalogPushedPageLine, catalogPackLine:
		c.mtx.Lock()
		c.counts[e.Message]++
		c.mtx.Unlock()
	}
	return nil
}

// get returns the entries of msg since the last reset.
func (c *lineCounts) get(msg string) int {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.counts[msg]
}

// reset zeroes every count.
func (c *lineCounts) reset() {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	clear(c.counts)
}
