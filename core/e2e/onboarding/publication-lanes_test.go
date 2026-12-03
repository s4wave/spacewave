//go:build e2e

package onboarding_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/util/ulid"
	storage_volume "github.com/s4wave/spacewave/bldr/storage/volume"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/object"
	"github.com/s4wave/spacewave/db/volume"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
)

// Environment of the device child process that TestPublicationLanesConvertPending
// kills mid-upload. TestMain reads lanesChildGateEnv.
const (
	// lanesChildGateEnv is the gate URL the child reaches the cloud through.
	lanesChildGateEnv = "SPACEWAVE_E2E_LANES_CHILD_GATE"
	// lanesChildDirEnv is the device's state directory.
	lanesChildDirEnv = "SPACEWAVE_E2E_LANES_CHILD_DIR"
	// lanesChildRefEnv is the Space's SharedObjectRef, base64 encoded.
	lanesChildRefEnv = "SPACEWAVE_E2E_LANES_CHILD_REF"
)

// lanesOfflineWrites is how many writes the device retains with uploads
// refused and publication lanes off.
const lanesOfflineWrites = 5

// lanesDeleteWindow is how long a restarted device must stay silent about a
// deleted Space.
const lanesDeleteWindow = 10 * time.Second

// freesOnLine is logged by an s4db Volume opened with collector frees on.
const freesOnLine = "volume collector frees on"

// TestPublicationLanesConvertPending is the rollout check of publication_lanes.
// A device on disk retains writes as whole-queue pending work with the switch
// off and its uploads refused, restarts with the switch on, and converts the
// stored work into lanes. A child process then uploads it and is killed with
// SIGKILL while a pack's commit is in flight; the device restarts, publishes
// everything, and a fresh reader reads the Space back from the coordinator.
// Last the device deletes the Space and restarts.
//
// It compares signed operations by their bytes, so it fails when the
// conversion, the kill or the publication loses an operation (neither posted
// nor covered by an accepted checkpoint), duplicates one (stored or posted
// twice) or invents one (stored or posted without being written).
func TestPublicationLanesConvertPending(t *testing.T) {
	if os.Getenv(lanesChildDirEnv) != "" {
		runPublicationLanesChild(t)
		return
	}

	// Bound the run.
	gate := newPublicationGate(t)
	ctx, cancel := context.WithTimeout(env.ctx, 8*time.Minute)
	t.Cleanup(cancel)
	off := &provider_spacewave.SyncConfig{}
	on := &provider_spacewave.SyncConfig{PublicationLanes: true}
	dir := t.TempDir()

	// Create the account and the Space with lanes off, and publish a write.
	dev := newClientStack(ctx, t, off, gate.url, dir, nil)
	username := "lanes-" + ulid.NewULID()
	password := []byte("test-password-" + ulid.NewULID())
	entry, err := dev.provider.CreateSpacewaveAccountAndSession(ctx, username, password, "", dev.sessions)
	if err != nil {
		t.Fatal(err)
	}
	sess := dev.mount(ctx, t, entry)
	account := sess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	setTestSubscriptionStatus(t, account.GetAccountID(), "active")
	setTestEmailVerified(t, ctx, account.GetAccountID(), "lanes-"+ulid.NewULID()+"@example.com")
	account.BumpLocalEpoch()
	if _, err := waitForSubscriptionStatus(ctx, account, "active"); err != nil {
		t.Fatal(err)
	}
	meta, err := space.NewSharedObjectMeta("Publication lanes")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := account.CreateSharedObject(ctx, ulid.NewULID(), meta, "", "")
	if err != nil {
		t.Fatal(err)
	}
	accountID, soID := account.GetAccountID(), ref.GetProviderResourceRef().GetId()
	ws := dev.mountSpace(ctx, t, sess, ref)
	setCatalogIndexPath(ctx, t, ws, 0)
	devStore := accountObjectStore(ctx, t, dev, accountID)
	waitStoredPublication(ctx, t, devStore, soID, "the first write to publish", publicationEmpty)

	// Refuse uploads and retain the offline writes as whole-queue work.
	gate.refuseUploads.Store(true)
	gate.reset()
	for i := 1; i <= lanesOfflineWrites; i++ {
		setCatalogIndexPath(ctx, t, ws, i)
	}
	waitStoredPublication(ctx, t, devStore, soID, "the offline writes to be retained", func(p *api.PendingSOPublication) bool {
		return len(p.GetOperations()) >= lanesOfflineWrites
	})
	assertNoFrees(t, dev)
	dev.release()

	// Read the stored work from disk before the lanes-on provider starts.
	var baseline *api.PendingSOPublication
	dev = newClientStack(ctx, t, on, gate.url, dir, func(s *catalogStack) {
		baseline = readStoredPublication(ctx, t, accountObjectStore(ctx, t, s, accountID), soID)
	})
	baseOps := opHashes(t, flattenOps(baseline))
	t.Logf("lanes: stored before conversion: %d aggregate operations, %d control, checkpoint=%v, lanes=%v",
		len(baseline.GetOperations()), len(baseline.GetControl()), baseline.GetCheckpoint() != nil, baseline.GetLanes() != nil)
	if baseline.GetLanes() != nil || len(baseline.GetOperations()) != lanesOfflineWrites {
		t.Fatalf("stored work before conversion = %d aggregate operations, lanes %v; want %d whole-queue operations",
			len(baseline.GetOperations()), baseline.GetLanes() != nil, lanesOfflineWrites)
	}
	assertUnique(t, "stored work before conversion", baseOps)

	// Mount with lanes on and uploads still refused, and write once more,
	// so the host stores the converted work.
	sess = dev.mount(ctx, t, onlySession(ctx, t, dev))
	ws = dev.mountSpace(ctx, t, sess, ref)
	waitCatalogIndexPath(ctx, t, ws, lanesOfflineWrites)
	setCatalogIndexPath(ctx, t, ws, lanesOfflineWrites+1)
	devStore = accountObjectStore(ctx, t, dev, accountID)
	stored := make(map[[sha256.Size]byte]bool, len(baseOps))
	for _, h := range baseOps {
		stored[h] = true
	}
	converted := waitStoredPublication(ctx, t, devStore, soID, "the converted work to be stored", func(p *api.PendingSOPublication) bool {
		if p.GetLanes() == nil {
			return false
		}
		for _, h := range opHashes(t, flattenOps(p)) {
			if !stored[h] {
				return true
			}
		}
		return false
	})
	convOps := opHashes(t, flattenOps(converted))
	t.Logf("lanes: stored after conversion: %d aggregate operations, %d batches, %d lane operations, checkpoint lane=%v",
		len(converted.GetOperations()), len(converted.GetLanes().GetBatches()), len(convOps), converted.GetLanes().GetCheckpoint() != nil)
	if len(converted.GetOperations()) != 0 || len(converted.GetControl()) != 0 {
		t.Fatalf("conversion left %d aggregate operations and %d control messages beside the lanes",
			len(converted.GetOperations()), len(converted.GetControl()))
	}
	assertUnique(t, "converted work", convOps)
	if len(convOps) != len(baseOps)+1 {
		t.Fatalf("converted work holds %d operations; want the %d stored and the one written after", len(convOps), len(baseOps))
	}
	for i, h := range baseOps {
		if convOps[i] != h {
			t.Fatalf("converted operation %d differs from stored operation %d", i, i)
		}
	}
	if baseline.GetCheckpoint() != nil && converted.GetLanes().GetCheckpoint() == nil {
		t.Fatal("conversion dropped the stored checkpoint")
	}
	if n := gate.acceptedOps(); n != 0 {
		t.Fatalf("the coordinator accepted %d operations with uploads refused", n)
	}
	assertNoFrees(t, dev)
	dev.release()

	// Upload in a child process, and kill it while a pack's commit is in flight.
	refData, err := ref.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	gate.refuseUploads.Store(false)
	gate.holdCommit.Store(true)
	childLog := filepath.Join(t.TempDir(), "child.log")
	logFile, err := os.Create(childLog)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPublicationLanesConvertPending$", "-test.v", "-test.timeout=5m")
	child.Env = append(os.Environ(),
		lanesChildGateEnv+"="+gate.url,
		lanesChildDirEnv+"="+dir,
		lanesChildRefEnv+"="+base64.StdEncoding.EncodeToString(refData),
	)
	child.Stdout, child.Stderr = logFile, logFile
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	select {
	case <-gate.held:
	case err := <-exited:
		_ = logFile.Close()
		t.Fatalf("the child exited before a pack commit: %v\n%s", err, tailFile(childLog))
	case <-ctx.Done():
		t.Fatalf("no pack commit reached the gate\n%s", tailFile(childLog))
	}
	postedBeforeKill, pushesBeforeKill := gate.postedOps(), gate.pushAdmissions()
	if err := child.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-exited
	_ = logFile.Close()
	gate.holdCommit.Store(false)
	t.Logf("lanes: killed the child with a pack commit in flight: %d pack admissions, %d operations posted before the kill",
		pushesBeforeKill, postedBeforeKill)
	if postedBeforeKill != 0 {
		t.Fatalf("the child posted %d operations before their pack committed", postedBeforeKill)
	}

	// Restart with lanes on; the kill must leave the stored operations as they were.
	var afterKill *api.PendingSOPublication
	gate.reset()
	dev = newClientStack(ctx, t, on, gate.url, dir, func(s *catalogStack) {
		afterKill = readStoredPublication(ctx, t, accountObjectStore(ctx, t, s, accountID), soID)
	})
	killOps := opHashes(t, flattenOps(afterKill))
	t.Logf("lanes: stored after the kill: %d lane operations, checkpoint lane=%v", len(killOps), afterKill.GetLanes().GetCheckpoint() != nil)
	if !equalHashes(killOps, convOps) {
		t.Fatalf("the kill changed the stored operations: %d before, %d after", len(convOps), len(killOps))
	}

	// Publish everything, and read the Space back from the coordinator.
	sess = dev.mount(ctx, t, onlySession(ctx, t, dev))
	account = sess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	ws = dev.mountSpace(ctx, t, sess, ref)
	devStore = accountObjectStore(ctx, t, dev, accountID)
	waitStoredPublication(ctx, t, devStore, soID, "the device to publish its work", publicationEmpty)
	waitCatalogIndexPath(ctx, t, ws, lanesOfflineWrites+1)
	reader := newClientStack(ctx, t, off, env.cloudURL, "", nil)
	readerSess := reader.mount(ctx, t, reader.login(ctx, t, username, password))
	readerWS := reader.mountSpace(ctx, t, readerSess, ref)
	waitCatalogIndexPath(ctx, t, readerWS, lanesOfflineWrites+1)

	// Account for every stored operation against what the coordinator saw.
	posted, accepted, checkpoints, unknown := gate.opCounts()
	t.Logf("lanes: after restart: %d operations posted, %d accepted, %d checkpoints accepted, %d unknown publication requests",
		sumCounts(posted), sumCounts(accepted), checkpoints, unknown)
	if unknown != 0 {
		t.Fatalf("the device made %d publication requests the gate could not decode", unknown)
	}
	expected := make(map[[sha256.Size]byte]bool, len(killOps))
	for _, h := range killOps {
		expected[h] = true
	}
	for h, n := range posted {
		if !expected[h] {
			t.Fatal("the device posted an operation it never stored")
		}
		if n > 1 {
			t.Fatalf("the device posted one operation %d times", n)
		}
	}
	superseded := 0
	for i, h := range killOps {
		switch {
		case accepted[h] == 1:
		case accepted[h] == 0 && checkpoints != 0:
			superseded++
		default:
			t.Fatalf("stored operation %d was accepted %d times with %d checkpoints accepted", i, accepted[h], checkpoints)
		}
	}
	t.Logf("lanes: read back write %d from the coordinator; %d operations accepted once, %d covered by an accepted checkpoint",
		lanesOfflineWrites+1, len(killOps)-superseded, superseded)

	// Delete the Space, and restart: the device must not publish to it again.
	beforeDelete, _ := readStoredRecord(ctx, t, devStore, soID)
	t.Logf("lanes: stored before delete: %s", describePublication(beforeDelete))
	if err := account.DeleteSharedObject(ctx, soID); err != nil {
		t.Fatal(err)
	}
	readerAccount := readerSess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	if err := readerAccount.RefreshSharedObjectList(ctx); err != nil {
		t.Fatal(err)
	}
	if readerAccount.HasCachedSharedObject(soID) {
		t.Fatal("the coordinator still lists the deleted Space")
	}
	assertNoFrees(t, dev)
	dev.release()
	gate.reset()
	var afterDelete *api.PendingSOPublication
	var recordFound bool
	dev = newClientStack(ctx, t, on, gate.url, dir, func(s *catalogStack) {
		afterDelete, recordFound = readStoredRecord(ctx, t, accountObjectStore(ctx, t, s, accountID), soID)
	})
	sess = dev.mount(ctx, t, onlySession(ctx, t, dev))
	account = sess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	if err := account.RefreshSharedObjectList(ctx); err != nil {
		t.Fatal(err)
	}
	if account.HasCachedSharedObject(soID) {
		t.Fatal("the restarted device lists the deleted Space")
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(lanesDeleteWindow):
	}
	t.Logf("lanes: after delete and restart: verified cache record kept=%v, stored %s, %d publication or upload requests in %s",
		recordFound, describePublication(afterDelete), gate.publicationRequests(), lanesDeleteWindow)
	if recordFound {
		t.Fatalf("the device kept the deleted Space's verified cache, with %s", describePublication(afterDelete))
	}
	if n := gate.publicationRequests(); n != 0 {
		t.Fatalf("the device made %d publication or upload requests after the delete", n)
	}
	assertNoFrees(t, dev)
}

// runPublicationLanesChild mounts the device in dir with lanes on through the
// parent's gate, then waits to be killed.
func runPublicationLanesChild(t *testing.T) {
	// Decode the Space the parent created.
	refData, err := base64.StdEncoding.DecodeString(os.Getenv(lanesChildRefEnv))
	if err != nil {
		t.Fatal(err)
	}
	ref := &sobject.SharedObjectRef{}
	if err := ref.UnmarshalVT(refData); err != nil {
		t.Fatal(err)
	}

	// Mount the device's Session and the Space, which starts the upload.
	ctx := env.ctx
	dev := newClientStack(ctx, t, &provider_spacewave.SyncConfig{PublicationLanes: true}, env.cloudURL, os.Getenv(lanesChildDirEnv), nil)
	sess := dev.mount(ctx, t, onlySession(ctx, t, dev))
	dev.mountSpace(ctx, t, sess, ref)
	t.Log("child: mounted the Space")
	<-ctx.Done()
}

// onlySession returns the stack's one Session.
func onlySession(ctx context.Context, t *testing.T, s *catalogStack) *session.SessionListEntry {
	t.Helper()
	entries, err := s.sessions.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("device lists %d sessions, want 1", len(entries))
	}
	return entries[0]
}

// accountObjectStore opens the account's object store in its storage Volume,
// mounted with the provider's own config, so the provider shares the mount.
// The stack holds both until it is released.
func accountObjectStore(ctx context.Context, t *testing.T, s *catalogStack, accountID string) object.ObjectStore {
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
	s.rels = append(s.rels, ref.Release)
	return handle.GetObjectStore()
}

// readStoredRecord returns the pending publication of soID's verified cache
// record and whether the record exists.
func readStoredRecord(ctx context.Context, t *testing.T, store object.ObjectStore, soID string) (*api.PendingSOPublication, bool) {
	t.Helper()
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	data, found, err := tx.Get(ctx, []byte(verifiedRecordPrefix+soID))
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return nil, false
	}
	record := &api.VerifiedSOStateCache{}
	if err := record.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	return record.GetPendingPublication(), true
}

// readStoredPublication returns the pending publication of soID's verified
// cache record, which must exist.
func readStoredPublication(ctx context.Context, t *testing.T, store object.ObjectStore, soID string) *api.PendingSOPublication {
	t.Helper()
	p, found := readStoredRecord(ctx, t, store, soID)
	if !found {
		t.Fatal("the device stored no verified cache for the Space")
	}
	return p
}

// waitStoredPublication polls soID's stored pending publication until done
// accepts it, and returns it.
func waitStoredPublication(
	ctx context.Context,
	t *testing.T,
	store object.ObjectStore,
	soID string,
	what string,
	done func(*api.PendingSOPublication) bool,
) *api.PendingSOPublication {
	t.Helper()
	for {
		p, _ := readStoredRecord(ctx, t, store, soID)
		if done(p) {
			return p
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v; stored %d aggregate and %d lane operations",
				what, ctx.Err(), len(p.GetOperations()), len(flattenOps(p))-len(p.GetOperations()))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// describePublication summarizes p's stored work for the log.
func describePublication(p *api.PendingSOPublication) string {
	return fmt.Sprintf("%d aggregate operations, %d control, checkpoint=%v, %d batches, %d lane operations, lane checkpoint=%v, first pending %d",
		len(p.GetOperations()), len(p.GetControl()), p.GetCheckpoint() != nil, len(p.GetLanes().GetBatches()),
		len(flattenOps(p))-len(p.GetOperations()), p.GetLanes().GetCheckpoint() != nil, p.GetFirstPendingUnixMilli())
}

// publicationEmpty reports whether p holds no work.
func publicationEmpty(p *api.PendingSOPublication) bool {
	return len(flattenOps(p)) == 0 && len(p.GetControl()) == 0 && p.GetCheckpoint() == nil &&
		p.GetLanes().GetCheckpoint() == nil && len(p.GetLanes().GetBatches()) == 0
}

// flattenOps returns p's aggregate operations followed by each lane batch's.
func flattenOps(p *api.PendingSOPublication) []*sobject.SOOperation {
	ops := append([]*sobject.SOOperation(nil), p.GetOperations()...)
	for _, b := range p.GetLanes().GetBatches() {
		ops = append(ops, b.GetOperations()...)
	}
	return ops
}

// opHashes returns the SHA-256 of each signed operation's encoding.
func opHashes(t *testing.T, ops []*sobject.SOOperation) [][sha256.Size]byte {
	t.Helper()
	out := make([][sha256.Size]byte, len(ops))
	for i, op := range ops {
		data, err := op.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		out[i] = sha256.Sum256(data)
	}
	return out
}

// assertUnique fails when hs holds one operation twice.
func assertUnique(t *testing.T, what string, hs [][sha256.Size]byte) {
	t.Helper()
	seen := make(map[[sha256.Size]byte]bool, len(hs))
	for _, h := range hs {
		if seen[h] {
			t.Fatalf("%s holds one operation twice", what)
		}
		seen[h] = true
	}
}

// equalHashes reports whether a and b list the same operations in order.
func equalHashes(a, b [][sha256.Size]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sumCounts returns the total of counts.
func sumCounts(counts map[[sha256.Size]byte]int) int {
	n := 0
	for _, c := range counts {
		n += c
	}
	return n
}

// assertNoFrees fails when one of the stack's Volumes opened with collector
// frees on.
func assertNoFrees(t *testing.T, s *catalogStack) {
	t.Helper()
	if n := s.counts.get(freesOnLine); n != 0 {
		t.Fatalf("%d Volumes opened with collector frees on", n)
	}
}

// tailFile returns the last 4 KiB of the file at path.
func tailFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	if len(data) > 4096 {
		data = data[len(data)-4096:]
	}
	return string(data)
}

// publicationGate forwards a device's requests to the coordinator. It can
// refuse every upload and publication request, or hold the first pack commit
// open until the caller goes away without forwarding it. It records each
// operation the device posts, by its encoding's hash, and whether the
// coordinator accepted it.
type publicationGate struct {
	// url is the gate's base URL.
	url string
	// refuseUploads answers each upload or publication request with 503.
	refuseUploads atomic.Bool
	// holdCommit holds pack commits open while set.
	holdCommit atomic.Bool
	// held is closed when the first commit is held.
	held chan struct{}
	// heldOnce closes held once.
	heldOnce sync.Once
	// closed is closed when the gate stops, releasing held commits.
	closed chan struct{}

	// mtx guards the fields below.
	mtx sync.Mutex
	// posted counts the posts of each operation.
	posted map[[sha256.Size]byte]int
	// accepted counts the posts of each operation the coordinator accepted.
	accepted map[[sha256.Size]byte]int
	// checkpoints counts the checkpoints the coordinator accepted.
	checkpoints int
	// unknown counts publication requests the gate could not decode.
	unknown int
	// admissions counts pack admissions forwarded.
	admissions int
	// requests counts upload and publication requests, refused or not.
	requests int
}

// newPublicationGate starts a gate in front of the coordinator. Test cleanup
// stops it.
func newPublicationGate(t *testing.T) *publicationGate {
	t.Helper()
	target, err := url.Parse(env.cloudURL)
	if err != nil {
		t.Fatal(err)
	}
	g := &publicationGate{held: make(chan struct{}), closed: make(chan struct{})}
	g.reset()
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.serve(proxy, w, r)
	}))
	t.Cleanup(func() {
		close(g.closed)
		server.CloseClientConnections()
		server.Close()
	})
	g.url = server.URL
	return g
}

// serve gates one request.
func (g *publicationGate) serve(proxy *httputil.ReverseProxy, w http.ResponseWriter, r *http.Request) {
	// Pass everything but uploads and publication.
	p := r.URL.Path
	kind := publicationKind(p)
	if kind == "" {
		proxy.ServeHTTP(w, r)
		return
	}
	g.mtx.Lock()
	g.requests++
	g.mtx.Unlock()
	if g.refuseUploads.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	// Hold a pack commit until the caller goes away. Reading the body to its
	// end lets the server see the connection close.
	if kind == "commit" && g.holdCommit.Load() {
		_, _ = io.Copy(io.Discard, r.Body)
		g.heldOnce.Do(func() { close(g.held) })
		select {
		case <-r.Context().Done():
		case <-g.closed:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	// Decode posted operations before forwarding them.
	var ops [][sha256.Size]byte
	decoded := true
	if kind == "ops" {
		body, err := io.ReadAll(r.Body)
		req := &api.PostOpsRequest{}
		if err != nil || req.UnmarshalVT(body) != nil {
			decoded = false
		}
		for _, op := range req.GetOperations() {
			data, err := op.MarshalVT()
			if err != nil {
				decoded = false
				break
			}
			ops = append(ops, sha256.Sum256(data))
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	}
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	proxy.ServeHTTP(rec, r)

	// Record what the coordinator accepted.
	ok := rec.status < 300
	g.mtx.Lock()
	defer g.mtx.Unlock()
	switch kind {
	case "ops":
		if !decoded {
			g.unknown++
		}
		for _, h := range ops {
			g.posted[h]++
			if ok {
				g.accepted[h]++
			}
		}
	case "op":
		g.unknown++
	case "checkpoint":
		if ok {
			g.checkpoints++
		}
	case "admission":
		g.admissions++
	}
}

// publicationKind names the upload or publication route of path, or returns
// "" for any other request.
func publicationKind(path string) string {
	switch {
	case strings.Contains(path, "/sync/push/") && strings.HasSuffix(path, "/commit"):
		return "commit"
	case strings.HasSuffix(path, "/sync/push"):
		return "admission"
	case strings.HasPrefix(path, "/api/sobject/") && strings.HasSuffix(path, "/ops"):
		return "ops"
	case strings.HasPrefix(path, "/api/sobject/") && strings.HasSuffix(path, "/op"):
		return "op"
	case strings.HasPrefix(path, "/api/sobject/") && strings.HasSuffix(path, "/checkpoint"):
		return "checkpoint"
	case strings.HasPrefix(path, "/api/sobject/") && strings.HasSuffix(path, "/control"):
		return "control"
	default:
		return ""
	}
}

// reset clears every count.
func (g *publicationGate) reset() {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	g.posted = make(map[[sha256.Size]byte]int)
	g.accepted = make(map[[sha256.Size]byte]int)
	g.checkpoints, g.unknown, g.admissions, g.requests = 0, 0, 0, 0
}

// opCounts returns copies of the posted and accepted counts, the checkpoints
// accepted and the undecodable publication requests.
func (g *publicationGate) opCounts() (posted, accepted map[[sha256.Size]byte]int, checkpoints, unknown int) {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	posted = make(map[[sha256.Size]byte]int, len(g.posted))
	for h, n := range g.posted {
		posted[h] = n
	}
	accepted = make(map[[sha256.Size]byte]int, len(g.accepted))
	for h, n := range g.accepted {
		accepted[h] = n
	}
	return posted, accepted, g.checkpoints, g.unknown
}

// postedOps returns the operation posts since the last reset.
func (g *publicationGate) postedOps() int {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	return sumCounts(g.posted)
}

// acceptedOps returns the operations the coordinator accepted since the last
// reset.
func (g *publicationGate) acceptedOps() int {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	return sumCounts(g.accepted)
}

// pushAdmissions returns the pack admissions forwarded since the last reset.
func (g *publicationGate) pushAdmissions() int {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	return g.admissions
}

// publicationRequests returns the upload and publication requests since the
// last reset.
func (g *publicationGate) publicationRequests() int {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	return g.requests
}

// statusRecorder records the status a handler writes.
type statusRecorder struct {
	http.ResponseWriter
	// status is the written status.
	status int
}

// WriteHeader records status and writes it.
func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}
