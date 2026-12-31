package execution_controller

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/cespare/xxhash/v2"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_tx "github.com/s4wave/spacewave/forge/execution/tx"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/semaphore"
)

const (
	// renewalGather is how long a claimWorker collects renewals before it opens
	// their transaction. Leases on one cadence wake within it.
	renewalGather = 250 * time.Millisecond
	// maxRenewalBatch bounds the renewals in one transaction, and so how long the
	// transaction holds the World's writer.
	maxRenewalBatch = 256
	// maxConcurrentReclaims bounds one Worker's reclaims that read or write the
	// World at once.
	maxConcurrentReclaims = 4
	// reclaimSpreadDivisor sets the reclaim spread to this fraction of the lease,
	// which is 5 seconds for DefaultClaimLease.
	reclaimSpreadDivisor = 60
)

// errNoRenewals ends a renewal transaction that has nothing to commit.
var errNoRenewals = errors.New("no claim renewals to commit")

// claimWorkerKey identifies the Worker whose Execution controllers share a
// claimWorker.
type claimWorkerKey struct {
	// engineID is the World engine holding the Executions.
	engineID string
	// workerObjectKey is the Worker object, or empty for unplaced controllers.
	workerObjectKey string
	// peerID is the configured peer of the controllers.
	peerID string
}

// claimWorkers holds the claimWorker of each Worker running Executions on a bus.
type claimWorkers struct {
	// bus looks up the World engines.
	bus bus.Bus
	// mtx guards workers and the references of each.
	mtx sync.Mutex
	// workers holds the claimWorkers with at least one reference.
	workers map[claimWorkerKey]*claimWorker
}

// newClaimWorkers constructs an empty set of claimWorkers on a bus.
func newClaimWorkers(b bus.Bus) *claimWorkers {
	return &claimWorkers{bus: b, workers: make(map[claimWorkerKey]*claimWorker)}
}

// acquire returns the claimWorker of key, starting it for its first reference.
// The caller must call release once. The last release stops the claimWorker.
func (s *claimWorkers) acquire(le *logrus.Entry, key claimWorkerKey) (w *claimWorker, release func()) {
	// Reference the running claimWorker, or start one on its own engine handle.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	w = s.workers[key]
	if w == nil {
		ctx, cancel := context.WithCancel(context.Background())
		w = &claimWorker{
			le:       le.WithField("worker", key.workerObjectKey),
			ctx:      ctx,
			cancel:   cancel,
			engine:   world.NewBusEngine(ctx, s.bus, key.engineID),
			phase:    hashParts(key.engineID, key.workerObjectKey, key.peerID),
			reclaims: semaphore.NewWeighted(maxConcurrentReclaims),
			runs:     make(map[string]chan struct{}),
		}
		s.workers[key] = w
	}
	w.addRef()

	return w, func() {
		// Stop the claimWorker once its last user is gone.
		s.mtx.Lock()
		defer s.mtx.Unlock()
		if w.dropRef() {
			delete(s.workers, key)
		}
	}
}

// claimWorker commits the claim renewals of one Worker's Executions together,
// bounds its reclaims and admits one run per Execution. Each renewal remains its
// own operation fenced by its Execution's claim ID and epoch, so one refusal
// affects no other Execution. A Worker that dies renews nothing, and each of its
// claims expires on its own committed lease.
type claimWorker struct {
	// le reports renewal batches.
	le *logrus.Entry
	// ctx ends with the last reference.
	ctx context.Context
	// cancel ends ctx.
	cancel context.CancelFunc
	// engine opens the renewal transactions.
	engine *world.BusEngine
	// phase offsets the renewal cadence from other Workers.
	phase uint64
	// reclaims admits the Worker's reclaims.
	reclaims *semaphore.Weighted
	// refs counts the users. claimWorkers.mtx guards it.
	refs int

	// mtx guards the fields below.
	mtx sync.Mutex
	// pending holds the renewals no batch has taken.
	pending []*claimRenewal
	// running is set while a goroutine commits batches.
	running bool
	// runs holds a channel for each Execution whose target runs or drains. It
	// closes when that run ended.
	runs map[string]chan struct{}
}

// claimRenewal is one lease's request to extend its claim.
type claimRenewal struct {
	// ctx ends when the lease no longer wants the renewal.
	ctx context.Context
	// objectKey is the Execution.
	objectKey string
	// sender is the peer holding the claim.
	sender peer.ID
	// op is the renewal, fenced by claim ID and epoch.
	op *execution_tx.Tx
	// done receives the outcome once. Its buffer keeps the batch from waiting for
	// a lease that left.
	done chan error
}

// addRef counts a user. The caller holds claimWorkers.mtx.
func (w *claimWorker) addRef() {
	w.refs++
}

// dropRef uncounts a user, and stops the claimWorker and returns true when it
// was the last. The caller holds claimWorkers.mtx.
func (w *claimWorker) dropRef() bool {
	w.refs--
	if w.refs != 0 {
		return false
	}
	w.cancel()
	return true
}

// admitReclaim waits for one of the Worker's reclaim slots. The caller must call
// release once the reclaim ended. It fails only when ctx ends.
func (w *claimWorker) admitReclaim(ctx context.Context) (release func(), err error) {
	if err := w.reclaims.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	return func() { w.reclaims.Release(1) }, nil
}

// admitRun waits until no earlier run of the Execution is left on this Worker.
// A controller released and started again resumes the claim of the first one,
// which nothing else fences while its target drains. The caller must call
// release once its target drained. waited reports that an earlier run ended
// meanwhile. admitRun fails only when ctx ends.
func (w *claimWorker) admitRun(ctx context.Context, objectKey string) (release func(), waited bool, err error) {
	for ; ; waited = true {
		// Take the Execution when it has no run.
		w.mtx.Lock()
		running := w.runs[objectKey]
		if running == nil {
			ended := make(chan struct{})
			w.runs[objectKey] = ended
			w.mtx.Unlock()
			return func() {
				w.mtx.Lock()
				delete(w.runs, objectKey)
				w.mtx.Unlock()
				close(ended)
			}, waited, nil
		}
		w.mtx.Unlock()

		// Wait for the earlier run to drain.
		select {
		case <-ctx.Done():
			return nil, waited, ctx.Err()
		case <-running:
		}
	}
}

// nextRenewal returns the first renewal time after now on the Worker's cadence.
// Leases of one duration share a cadence, so their renewals fall due together,
// at most a third of the duration after now.
func (w *claimWorker) nextRenewal(now time.Time, duration time.Duration) time.Time {
	period := duration / 3
	offset := hashWithin(w.phase, period)
	return now.Add(-offset).Truncate(period).Add(period + offset)
}

// renew extends a claim's lease to expiry in the Worker's next batch. It returns
// nil only after the extension committed, and returns early when ctx ends.
func (w *claimWorker) renew(ctx context.Context, objectKey string, claim *forge_execution.Claim, expiry time.Time, sender peer.ID) error {
	// Queue the renewal, starting the batch goroutine when none runs.
	r := &claimRenewal{
		ctx:       ctx,
		objectKey: objectKey,
		sender:    sender,
		op:        execution_tx.NewTxRenewClaim(claim, expiry),
		done:      make(chan error, 1),
	}
	w.mtx.Lock()
	w.pending = append(w.pending, r)
	if !w.running {
		w.running = true
		go w.commitPending()
	}
	w.mtx.Unlock()

	// Wait for the batch without outliving the lease.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-r.done:
		return err
	}
}

// commitPending commits batches until no renewal is pending. One batch runs at a
// time, so a Worker holds at most one place in the World's writer queue for its
// renewals, and those that arrive meanwhile share the next batch.
func (w *claimWorker) commitPending() {
	for {
		// Collect the renewals that fall due together.
		waitTimer(w.ctx, time.Now().Add(renewalGather))
		batch := w.takePending()
		if len(batch) == 0 {
			return
		}
		w.renewBatch(batch)
	}
}

// takePending returns up to maxRenewalBatch renewals whose leases still wait. It
// returns none, and marks the batch goroutine stopped, when nothing is pending.
func (w *claimWorker) takePending() []*claimRenewal {
	// Drop the renewals whose lease left while they waited.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	w.pending = waitingRenewals(w.pending)

	// Take the oldest renewals and leave the rest for the next batch.
	n := min(len(w.pending), maxRenewalBatch)
	batch := w.pending[:n:n]
	w.pending = w.pending[n:]
	w.running = n != 0
	return batch
}

// renewBatch commits a batch and answers each of its renewals. It ends early once
// every lease in the batch has left.
func (w *claimWorker) renewBatch(batch []*claimRenewal) {
	// Give up the writer queue when no lease waits for the batch any longer.
	ctx, cancel := context.WithCancel(w.ctx)
	defer cancel()
	var waiting atomic.Int64
	waiting.Store(int64(len(batch)))
	for _, r := range batch {
		stop := context.AfterFunc(r.ctx, func() {
			if waiting.Add(-1) == 0 {
				cancel()
			}
		})
		defer stop()
	}

	// Commit the batch, setting aside a renewal that breaks the transaction so
	// it cannot expire the leases that share its batch.
	batch = w.prepareBatch(ctx, batch)
	for len(batch) != 0 {
		refused, broken, err := w.commitBatch(ctx, batch)
		if broken >= 0 {
			batch[broken].done <- err
			batch = waitingRenewals(append(batch[:broken:broken], batch[broken+1:]...))
			continue
		}
		for i, r := range batch {
			if refused[i] != nil {
				r.done <- refused[i]
			} else {
				r.done <- err
			}
		}
		return
	}
}

// prepareBatch reads the batch's Executions before the transaction takes the
// World's writer, so the writer finds their blocks cached. It answers renewals of
// completed Executions, and returns the others.
func (w *claimWorker) prepareBatch(ctx context.Context, batch []*claimRenewal) []*claimRenewal {
	// Read every Execution in one pass. The transaction decides without this read
	// when it fails.
	keys := make([]string, len(batch))
	for i, r := range batch {
		keys[i] = r.objectKey
	}
	var executions []*world.ObjectBodyResult[*forge_execution.Execution]
	err := world.ExecTransaction(ctx, w.engine, false, func(ctx context.Context, ws world.WorldState) error {
		var err error
		executions, err = world.LookupObjectBodies[forge_execution.Execution](ctx, ws, keys)
		return err
	})
	if err != nil {
		w.le.WithError(err).Debug("read executions before renewing their claims")
		return batch
	}

	// Refuse the renewals of Executions that settled since they were queued.
	live := make([]*claimRenewal, 0, len(batch))
	for i, r := range batch {
		if executions[i].Body.IsComplete() {
			r.done <- errors.Errorf("execution %s is complete", r.objectKey)
			continue
		}
		live = append(live, r)
	}
	return live
}

// commitBatch applies a batch in one World transaction. refused holds the
// refusal of each renewal its claim no longer permits. The others share err,
// which is nil once they committed. When one renewal failed otherwise, nothing
// committed, broken is its index and err its failure; broken is otherwise -1.
func (w *claimWorker) commitBatch(ctx context.Context, batch []*claimRenewal) (refused []error, broken int, err error) {
	// Apply each renewal under its own claim, starting over on a new World head.
	refused = make([]error, len(batch))
	err = world.ExecTransaction(ctx, w.engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Skip a lease that fenced itself while the batch waited for the writer. A
		// refused operation writes nothing, so the batch goes on without it.
		clear(refused)
		broken = -1
		applied := 0
		for i, r := range batch {
			if refused[i] = r.ctx.Err(); refused[i] != nil {
				continue
			}
			err := applyRenewal(ctx, ws, r)
			switch {
			case err == nil:
				applied++
			case execution_tx.IsClaimFenced(err) || errors.Is(err, world.ErrObjectNotFound):
				refused[i] = err
			case ctx.Err() != nil || world.IsSuperseded(err) || errors.Is(err, tx.ErrDiscarded):
				return err
			default:
				broken = i
				return err
			}
		}

		// Commit only an extended lease.
		if applied == 0 {
			return errNoRenewals
		}
		return nil
	})
	if errors.Is(err, errNoRenewals) {
		err = nil
	}
	return refused, broken, err
}

// applyRenewal applies one renewal to its Execution in the batch's transaction.
func applyRenewal(ctx context.Context, ws world.WorldState, r *claimRenewal) error {
	// Look up the Execution object.
	obj, err := world.MustGetObject(ctx, ws, r.objectKey)
	if err != nil {
		return err
	}
	defer world.ReleaseObjectState(obj)

	// Apply the renewal as the peer holding the claim.
	_, _, err = obj.ApplyObjectOp(ctx, r.op, r.sender)
	return err
}

// waitingRenewals returns the renewals whose leases still wait, in a new slice.
func waitingRenewals(renewals []*claimRenewal) []*claimRenewal {
	var out []*claimRenewal
	for _, r := range renewals {
		if r.ctx.Err() == nil {
			out = append(out, r)
		}
	}
	return out
}

// reclaimDelay returns how long after a claim's expiry claimID may reclaim the
// Execution. It spreads claims that expired together, and the controllers
// contending for one claim, over a fixed fraction of the lease. A retry keeps
// its delay, so a failure never postpones recovery further.
func reclaimDelay(claimID, objectKey string, epoch uint64, lease time.Duration) time.Duration {
	return hashWithin(hashParts(claimID, objectKey, strconv.FormatUint(epoch, 10)), lease/reclaimSpreadDivisor)
}

// hashParts hashes parts with a separator between them.
func hashParts(parts ...string) uint64 {
	h := xxhash.New()
	for _, part := range parts {
		_, _ = h.WriteString(part)
		_, _ = h.WriteString("\x00")
	}
	return h.Sum64()
}

// hashWithin maps a hash to a duration in [0, limit), or 0 for an empty range.
func hashWithin(hash uint64, limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	return time.Duration(hash % uint64(limit)) //nolint:gosec // the remainder is below limit.
}
