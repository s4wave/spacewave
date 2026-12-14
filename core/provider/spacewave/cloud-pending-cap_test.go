package provider_spacewave

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// capTestCloud is a fake Cloud that holds posted operations up to
// MaxPeerPendingBytes per author, refusing a whole batch over it with
// pending_operations_limit as the Cloud's addPending does, and skipping
// operations it holds or a checkpoint covered.
type capTestCloud struct {
	// mtx guards the fields below.
	mtx sync.Mutex
	// held are the pending operations by signed body, with their sizes.
	held map[string]int
	// covered are the operations a checkpoint covered by signed body.
	covered map[string]struct{}
	// refusals counts the refused batches.
	refusals int
}

// serveOps answers an operation batch post.
func (c *capTestCloud) serveOps(w http.ResponseWriter, r *http.Request) {
	// Decode the batch and find the operations the Cloud does not hold.
	body, err := io.ReadAll(r.Body)
	req := &api.PostOpsRequest{}
	if err == nil {
		err = req.UnmarshalVT(body)
	}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	var heldBytes, addBytes int
	for _, size := range c.held {
		heldBytes += size
	}
	fresh := make(map[string]int)
	for _, op := range req.GetOperations() {
		key := string(op.GetInner())
		_, held := c.held[key]
		_, covered := c.covered[key]
		if !held && !covered {
			fresh[key] = op.SizeVT()
			addBytes += op.SizeVT()
		}
	}

	// Refuse the whole batch over the cap, or hold it.
	if heldBytes+addBytes > sobject.MaxPeerPendingBytes {
		c.refusals++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"pending_operations_limit","message":"This writer is waiting for a checkpoint before adding more changes","retryable":true}`))
		return
	}
	for key, size := range fresh {
		c.held[key] = size
	}
	w.Header().Set("Content-Type", "application/protobuf")
	w.WriteHeader(http.StatusOK)
}

// checkpoint covers every held operation, as the device's checkpoint over
// the Cloud-ordered prefix does once it is posted.
func (c *capTestCloud) checkpoint() {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	for key := range c.held {
		c.covered[key] = struct{}{}
	}
	clear(c.held)
}

// received returns how many distinct operations the Cloud took.
func (c *capTestCloud) received() int {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return len(c.held) + len(c.covered)
}

// TestCloudPublicationRetriesRefusedBatch checks PendingByteCap.tla
// NoLostWrite and PostBatch on the Cloud path. A device offline from the
// Cloud accepts 400 writes of 20 KiB, about twice MaxPeerPendingBytes, and
// keeps them pending. Once online, the Cloud refuses the batch that crosses
// its cap; the device keeps the refused work, and posts it again after a
// checkpoint frees room, until the Cloud holds every write. The fake Cloud's
// checkpoint stands in for the device's checkpoint post, which this change
// does not touch; TestOfflineWriterKeepsEveryWrite drives the real
// checkpointer on the peer path.
func TestCloudPublicationRetriesRefusedBatch(t *testing.T) {
	// Serve a Cloud that enforces the per author cap.
	cloud := &capTestCloud{held: make(map[string]int), covered: make(map[string]struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/ops") {
			t.Errorf("unexpected publication route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		cloud.serveOps(w, r)
	}))
	t.Cleanup(server.Close)

	// Accept the writes offline through the local write path.
	initial, key := newTestGenesisState(t)
	host := newCapTestHost(t, server, initial, key)
	const writes = 400
	ops := buildCapTestChain(t, initial, key, writes, 20<<10)
	for i, op := range ops {
		base := host.stateCtr.GetValue()
		written := base.CloneVT()
		insertCapTestOp(written, op)
		if err := host.acceptLocalWrite(t.Context(), base, written); err != nil {
			t.Fatalf("offline write %d of %d: %v", i+1, writes, err)
		}
	}
	if n := len(host.pendingPublication().GetOperations()); n != writes {
		t.Fatalf("pending publication holds %d operations, want %d", n, writes)
	}

	// Publish until nothing is pending. Each refusal keeps the work pending,
	// and a checkpoint frees room at the Cloud before the next flush.
	for round := 0; ; round++ {
		if round == 16 {
			t.Fatalf("writes not published after %d flushes: the Cloud holds %d", round, cloud.received())
		}
		err := host.publishCheckpoint(t.Context(), host.pendingPublication(), time.Now())
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), "pending_operations_limit") {
			t.Fatalf("flush %d: %v", round, err)
		}
		if n := len(host.pendingPublication().GetOperations()); n != writes {
			t.Fatalf("refused flush %d left %d operations pending, want %d", round, n, writes)
		}
		cloud.checkpoint()
	}

	// The Cloud holds every write, and the device holds no pending work.
	if cloud.refusals == 0 {
		t.Fatal("the Cloud never refused a batch; the writes did not exceed its cap")
	}
	if n := cloud.received(); n != writes {
		t.Fatalf("the Cloud holds %d operations, want %d", n, writes)
	}
	if pending := host.pendingPublication(); pending != nil {
		t.Fatalf("published work stayed pending: %d operations", len(pending.GetOperations()))
	}
}

// TestCloudPulledStateRefusesOversizedBatch checks PendingByteCap.tla
// RemoteCap on the device's own checks of what it pulls: a Cloud change log
// batch that would hold an author above MaxPeerPendingBytes is refused, and
// so is a pulled state above the cap.
func TestCloudPulledStateRefusesOversizedBatch(t *testing.T) {
	// Build an author chain just over the cap.
	initial, key := newTestGenesisState(t)
	ops := buildCapTestChain(t, initial, key, 220, 20<<10)

	// Apply the chain as change log batches until the cap refuses one.
	state := initial.CloneVT()
	var refused error
	for i := 0; i < len(ops) && refused == nil; i += 10 {
		data, err := (&api.PostOpsRequest{Operations: ops[i:min(i+10, len(ops))]}).MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		refused = applyChangeLogEntry(testSharedObjectID, state, &api.SOStateDeltaEntry{ChangeType: "ops", ChangeData: data})
	}
	if !errors.Is(refused, sobject.ErrPendingOperationsLimit) {
		t.Fatalf("oversized change log batch: err %v, want ErrPendingOperationsLimit", refused)
	}

	// A pulled state above the cap fails verification.
	pulled := initial.CloneVT()
	for _, op := range ops {
		insertCapTestOp(pulled, op)
	}
	host := &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), soID: testSharedObjectID,
		stateCtr: ccontainer.NewCContainer(initial), verifiedConfig: initial.GetConfig(),
		lastConfigChainHash: initial.GetConfig().GetConfigChainHash(), cloudState: initial.CloneVT(),
	}
	if err := host.verifyPulledState(pulled); !errors.Is(err, sobject.ErrPendingOperationsLimit) {
		t.Fatalf("pulled state over the cap: err %v, want ErrPendingOperationsLimit", err)
	}
}

// newCapTestHost builds a whole-queue publication host for initial whose
// verified state persists to an in-memory account store.
func newCapTestHost(t *testing.T, server *httptest.Server, initial *sobject.SOState, key crypto.PrivKey) *cloudSOHost {
	peerID := mustPeerID(t, key)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	return &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), client: newTestPublicationClient(server, key, peerID),
		soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
		verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
		cloudState: initial.CloneVT(),
		persistVerifiedStateCache: func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
			return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
		},
	}
}

// buildCapTestChain signs n operations of size bytes each as key, chained
// from the start of key's chain under state's config and key epoch.
func buildCapTestChain(t *testing.T, state *sobject.SOState, key crypto.PrivKey, n, size int) []*sobject.SOOperation {
	t.Helper()
	ops := make([]*sobject.SOOperation, 0, n)
	var prev []byte
	for i := range n {
		link := &sobject.SOOperationLink{
			Nonce:      uint64(i + 1),
			PrevOpHash: prev,
			ConfigHash: state.GetConfig().GetConfigChainHash(),
			KeyEpoch:   state.CurrentKeyEpoch().GetEpoch(),
		}
		op, err := sobject.BuildSOOperation(testSharedObjectID, key, bytes.Repeat([]byte{byte(i)}, size), link, sobject.NewSOOperationLocalID())
		if err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op)
		prev = op.Hash()
	}
	return ops
}

// insertCapTestOp inserts op into state's operations in hash order.
func insertCapTestOp(state *sobject.SOState, op *sobject.SOOperation) {
	h := op.Hash()
	i, _ := slices.BinarySearchFunc(state.Ops, h, func(a *sobject.SOOperation, b []byte) int {
		return bytes.Compare(a.Hash(), b)
	})
	state.Ops = slices.Insert(state.Ops, i, op)
}
