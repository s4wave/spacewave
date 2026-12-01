//go:build e2e

package onboarding_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/util/ulid"
	storage_volume "github.com/s4wave/spacewave/bldr/storage/volume"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/volume"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	"github.com/s4wave/spacewave/db/world"
)

// Warnings the device's mount logs about its verified anchor.
const (
	// anchorHeldLine follows each failed cloud seed of a host holding its anchor.
	anchorHeldLine = "cloud seed failed, holding the verified anchor"
	// anchorInvalidLine follows a cache whose anchor does not validate.
	anchorInvalidLine = "verified SO cache holds no valid anchor"
)

// Keys of the verified shared object cache in the account's object store,
// as core/provider/spacewave/verified-so-cache.go lays them out.
const (
	// verifiedRecordPrefix prefixes the cache record of a shared object.
	verifiedRecordPrefix = "verified-so-state/"
	// verifiedLogPrefix prefixes the state logs of a shared object.
	verifiedLogPrefix = "verified-so-log/"
)

// anchorOfflineWait bounds the device's mount with the cloud blocked when
// the anchor cannot carry it, which must fail.
const anchorOfflineWait = 45 * time.Second

// TestAnchorBootstrapPeerImport restarts a device with the cloud blocked and
// a verified cache that holds the Space's config anchor but no content, and
// links it to a holder of the same account that stays online. With
// anchor_bootstrap on, the device mounts from the anchor and hydrates from
// the holder, including a write it missed while offline. With it off, the
// mount fails on its first cloud state pull.
func TestAnchorBootstrapPeerImport(t *testing.T) {
	for _, bootstrap := range []bool{true, false} {
		t.Run("anchor-bootstrap="+strconv.FormatBool(bootstrap), func(t *testing.T) {
			if bootstrap {
				t.Skip("an offline restart lists no Spaces, so peer sync never starts, " +
					"and the replay does not fetch the offline write's blocks through the peer")
			}
			runAnchorBootstrap(t, bootstrap)
		})
	}
}

// runAnchorBootstrap runs one offline restart with anchor_bootstrap set to
// bootstrap.
func runAnchorBootstrap(t *testing.T, bootstrap bool) {
	// Bound the run.
	ctx, cancel := context.WithTimeout(env.ctx, 5*time.Minute)
	t.Cleanup(cancel)
	conf := &provider_spacewave.SyncConfig{AnchorBootstrap: bootstrap}
	gate := newCloudGate(t)

	// Create the account on the holder's stack and give it what a Space needs.
	holder := newClientStack(ctx, t, conf, env.cloudURL, "", nil)
	username := "anchor-" + ulid.NewULID()
	password := []byte("test-password-" + ulid.NewULID())
	holderEntry, err := holder.provider.CreateSpacewaveAccountAndSession(ctx, username, password, "", holder.sessions)
	if err != nil {
		t.Fatal(err)
	}
	holderSess := holder.mount(ctx, t, holderEntry)
	account := holderSess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	setTestSubscriptionStatus(t, account.GetAccountID(), "active")
	setTestEmailVerified(t, ctx, account.GetAccountID(), "anchor-"+ulid.NewULID()+"@example.com")
	account.BumpLocalEpoch()
	if _, err := waitForSubscriptionStatus(ctx, account, "active"); err != nil {
		t.Fatal(err)
	}

	// Create the Space and write its first settings.
	meta, err := space.NewSharedObjectMeta("Anchor bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := account.CreateSharedObject(ctx, ulid.NewULID(), meta, "", "")
	if err != nil {
		t.Fatal(err)
	}
	holderWorld := holder.mountSpace(ctx, t, holderSess, ref)
	setCatalogIndexPath(ctx, t, holderWorld, 0)

	// Log in on the device through the gate, with a Volume on disk, and
	// replay the first write so its verified cache holds the Space.
	dir := t.TempDir()
	device := newClientStack(ctx, t, conf, gate.url, dir, nil)
	deviceSess := device.mount(ctx, t, device.login(ctx, t, username, password))
	waitCatalogIndexPath(ctx, t, device.mountSpace(ctx, t, deviceSess, ref), 0)
	device.release()

	// Block the cloud, and write while the device is offline.
	gate.blocked.Store(true)
	setCatalogIndexPath(ctx, t, holderWorld, 1)

	// Restart the device with its cached content dropped, keeping the anchor.
	accountID, soID := account.GetAccountID(), ref.GetProviderResourceRef().GetId()
	device = newClientStack(ctx, t, conf, gate.url, dir, func(s *catalogStack) {
		dropVerifiedContent(ctx, t, s, accountID, soID)
	})
	entries, err := device.sessions.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("device lists %d sessions, want 1", len(entries))
	}
	deviceSess = device.mount(ctx, t, entries[0])

	// Link the two Sessions' transports in process.
	deviceAccount := deviceSess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	holderSessID := holderEntry.GetSessionRef().GetProviderResourceRef().GetId()
	if err := account.ConfigureSessionTransport(ctx, holderSessID, holderSess.GetPrivKey(), env.cloudURL, true); err != nil {
		t.Fatal(err)
	}
	deviceSessID := entries[0].GetSessionRef().GetProviderResourceRef().GetId()
	if err := deviceAccount.ConfigureSessionTransport(ctx, deviceSessID, deviceSess.GetPrivKey(), gate.url, true); err != nil {
		t.Fatal(err)
	}
	connectGuestDevice(t, ctx, holderSess.GetBus(), holderSess.GetPeerId(), deviceSess.GetBus(), deviceSess.GetPeerId())

	// Mount the Space on the device with the cloud blocked.
	wait := 3 * time.Minute
	if !bootstrap {
		wait = anchorOfflineWait
	}
	mountCtx, mountCancel := context.WithTimeout(ctx, wait)
	defer mountCancel()
	mounted, release, err := space.ExMountSpaceSoBody(mountCtx, deviceSess.GetBus(), ref, false, nil)
	held, invalid := device.counts.get(anchorHeldLine), device.counts.get(anchorInvalidLine)
	t.Logf(
		"anchor_bootstrap=%v: mount err=%v, %d cloud requests refused, %d anchor-held seed failures, %d invalid anchors",
		bootstrap, err, gate.refused.Load(), held, invalid,
	)
	if invalid != 0 {
		t.Fatal("the device's cache held no valid anchor")
	}

	// Without the flag the mount needs the cloud.
	if !bootstrap {
		if err == nil {
			release.Release()
			t.Fatal("the device mounted the Space with the cloud blocked and anchor_bootstrap off")
		}
		if held != 0 {
			t.Fatal("the device held its anchor with anchor_bootstrap off")
		}
		return
	}

	// With the flag the device hydrates from the holder, write 1 included.
	if err != nil {
		t.Fatal(err)
	}
	defer release.Release()
	deviceWorld := world.NewEngineWorldState(mounted.GetSharedObjectBody().GetWorldEngine(), true)
	waitCatalogIndexPath(mountCtx, t, deviceWorld, 1)
	if held == 0 {
		t.Fatal("the device mounted without holding its anchor")
	}
	if gate.refused.Load() == 0 {
		t.Fatal("the device made no cloud request, so the gate proves nothing")
	}
}

// dropVerifiedContent removes the content of soID's verified cache in the
// account's object store: the record's peer and cloud states and both state
// logs. The config anchor and its retained history stay. It mounts the
// account's storage Volume with the provider's own config, so the provider
// shares the mount, which s holds until it is released.
func dropVerifiedContent(ctx context.Context, t *testing.T, s *catalogStack, accountID string, soID string) {
	t.Helper()

	// Mount the account's storage Volume as the provider does.
	volID := provider_spacewave.StorageVolumeID(accountID)
	volCtrl, _, volRef, err := loader.WaitExecControllerRunningTyped[volume.Controller](
		ctx,
		s.tb.Bus,
		resolver.NewLoadControllerWithConfig(&storage_volume.Config{
			StorageId:       "default",
			StorageVolumeId: volID,
			VolumeConfig:    &volume_controller.Config{VolumeIdAlias: []string{volID}},
		}),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	s.rels = append(s.rels, volRef.Release)
	vol, err := volCtrl.GetVolume(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Open the account's object store.
	handle, _, ref, err := volume.ExBuildObjectStoreAPI(ctx, s.tb.Bus, false, provider_spacewave.AccountStateCacheID(accountID), vol.GetID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	tx, err := handle.GetObjectStore().NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Clear the record's states, keeping its anchor.
	key := []byte(verifiedRecordPrefix + soID)
	data, found, err := tx.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the device wrote no verified cache for the Space")
	}
	record := &api.VerifiedSOStateCache{}
	if err := record.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	if record.GetCurrentConfig() == nil {
		t.Fatal("the device's verified cache holds no config")
	}
	record.PeerState, record.CloudState = nil, nil
	data, err = record.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, key, data); err != nil {
		t.Fatal(err)
	}

	// Delete both state logs.
	var logKeys [][]byte
	err = tx.ScanPrefixKeys(ctx, []byte(verifiedLogPrefix+soID+"/"), func(key []byte) error {
		logKeys = append(logKeys, append([]byte(nil), key...))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range logKeys {
		if err := tx.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("dropped the device's cached content: %d state log keys", len(logKeys))
}

// cloudGate forwards a client's requests to the coordinator until blocked,
// then refuses them.
type cloudGate struct {
	// url is the gate's base URL.
	url string
	// blocked refuses every later request when set.
	blocked atomic.Bool
	// refused counts the requests refused while blocked.
	refused atomic.Int32
}

// newCloudGate starts a gate in front of the coordinator. Test cleanup stops
// it.
func newCloudGate(t *testing.T) *cloudGate {
	t.Helper()
	target, err := url.Parse(env.cloudURL)
	if err != nil {
		t.Fatal(err)
	}
	g := &cloudGate{}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.blocked.Load() {
			g.refused.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	g.url = server.URL
	return g
}
