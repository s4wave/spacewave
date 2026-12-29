package provider_local

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/s4wave/spacewave/core/provider/local/peersync"
	"github.com/s4wave/spacewave/db/block"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
	"github.com/sirupsen/logrus"
)

// peerReadWait is the default bound of a read from peers. Without a peer
// session the solicit store waits for one indefinitely, so a block every other
// tier lacks would hang its reader. Past the bound the read fails with
// block.ErrUnavailable. A read from a store that measures each read's progress
// ends only once the bound passes with nothing arriving toward it, as
// stallBound describes: on a slow link a peer's answers queue behind each other
// in its session, so one answer can take longer than the bound while the link
// stays busy.
const peerReadWait = 3 * time.Second

// peerReadPauseMin and peerReadPauseMax bound the pause after a peer read
// that failed, before asking again.
const (
	peerReadPauseMin = 50 * time.Millisecond
	peerReadPauseMax = 5 * time.Second
)

// peerReadBound is the bound of a read from peers, SetPeerReadWait's value.
var peerReadBound atomic.Int64

// errPeerStalled marks a peer read that ended because nothing arrived within
// its bound. Unlike a peer's answer that it lacks the block, a stall proves
// nothing about whether any peer holds the block: the link may have dropped
// with the session left open, so the block may arrive without a new session.
var errPeerStalled = errors.New("nothing arrived")

// SetPeerReadWait bounds each read from peers, from the next read on. Zero or
// less restores peerReadWait. Within the bound a failed read, such as one the
// peer answered with an error because a tier of its own was away, asks again
// after a pause that backs off to peerReadPauseMax, and a read with no peer
// session waits for one and asks as soon as it connects. A peer's answer that
// it lacks the block is final. A backend whose blocks are still served by the
// World's old owner sets a bound long enough to outlast that owner's restarts.
// Programs that embed the provider call it; nothing in this repository does.
func SetPeerReadWait(d time.Duration) {
	peerReadBound.Store(int64(max(d, 0)))
}

// peerReadLimit returns the bound of a read from peers.
func peerReadLimit() time.Duration {
	if d := time.Duration(peerReadBound.Load()); d > 0 {
		return d
	}
	return peerReadWait
}

// peerMissReport is the shortest interval between two reports of the blocks
// that reached the peers. A replica that backfills reads every block from
// peers, so a report per block would log millions of lines.
const peerMissReport = time.Minute

// peerMissLog is the peer source of a placed store's reads. A chain's read
// reaches it only after the local store, the backend and the read fallback all
// missed, so it reports the misses, at most once per peerMissReport with their
// count and the latest ref, before asking peers, and gives the peers
// peerReadWait to serve it. A read racing a paused backend, as racingBackend
// reports, reaches it before the backend answered: it reports nothing, and
// asks no peer while none is connected, since the chain asks the peers again
// once the backend missed. A foreground read, such as a PendingStore.Flush pin,
// asks the peer store once, which reports the block unavailable at once with
// no session to ask, and asks again only while a session stays open; only a
// block.WithWaitingRead read waits for peers to connect. It serves reads only
// and never asks peers about existence.
type peerMissLog struct {
	// StoreOps is the peer store.
	block.StoreOps
	// le logs the misses.
	le *logrus.Entry
	// misses counts the misses between reports.
	misses *peerMisses
	// counts counts the outcomes of the peer reads, or is nil.
	counts *peerReadCounts
	// unserved holds the refs the peers refused, or is nil to always ask.
	unserved *unservedRefs
}

// peerMisses counts the misses since the last report.
type peerMisses struct {
	// mtx guards the fields below.
	mtx sync.Mutex
	// n is the number of misses since the last report.
	n uint64
	// last is when the last report was logged.
	last time.Time
}

// peerStores is what a placed store reads of the account's peers.
type peerStores interface {
	// Store returns the store that reads a bucket from peers, or nil.
	Store(bucketID string) block.StoreOps
	// WaitStore waits for such a store, and returns nil when ctx ends first or
	// none will come.
	WaitStore(ctx context.Context, bucketID string) block.StoreOps
	// Status returns how ready the peers are.
	Status() peersync.Status
}

// newPeerMissSource wraps peers so the blocks that reach them are reported.
// While peers serves no store, its status decides the read. An account that needs no P2P sync reads
// no peers, so a block every other source lacks is not found. Once the bucket
// had peers in this process, a read while it has none, as across a Session
// transport restart or before the next P2P sync lifecycle publishes the
// bucket's store, waits for them within the peer read bound,
// rather than finding no peers and reporting a block missing that a peer
// still holds. Otherwise a starting source reports the block unavailable at
// once, as startingPeers describes, and a running source that serves no store
// for the bucket has no peer to ask. Each peer read counts its outcome in
// counts, which may be nil.
func newPeerMissSource(
	le *logrus.Entry,
	bucketID string,
	peers peerStores,
	counts *peerReadCounts,
) func() block.StoreOps {
	// Share the miss log and the refused refs across the source's reads, and
	// remember whether the bucket ever had peers.
	misses, unserved := &peerMisses{}, newUnservedRefs()
	var hadPeers atomic.Bool

	// Resolve the peer store of each read.
	return func() block.StoreOps {
		// Read the peers' store, or decide the read by the source's status.
		store := peers.Store(bucketID)
		status := peersync.StatusRunning
		if store == nil {
			status = peers.Status()
		}
		switch {
		case store != nil:
			hadPeers.Store(true)
		case status == peersync.StatusNotNeeded:
			return nil
		case hadPeers.Load():
			store = &returningPeers{peers: peers, bucketID: bucketID}
		case status == peersync.StatusStarting:
			return startingPeers{}
		default:
			return nil
		}
		return &peerMissLog{StoreOps: store, le: le, misses: misses, counts: counts, unserved: unserved}
	}
}

// startingPeers is the peer store while P2P sync starts, or before auto-start
// decided whether the account needs it. A read reports the block unavailable
// at once: a peer may hold it, and a foreground read never waits for a
// source to start. Existence checks answer as an empty store, since peers
// never answer them, as peerMissLog.GetBlockExists describes.
type startingPeers struct {
	block.NopStoreOps
}

// BeginReadOperation returns the store itself.
func (p startingPeers) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return p, func() {}, nil
}

// GetBlock reports the block unavailable as GetStoredBlock does.
func (p startingPeers) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	_, err := p.GetStoredBlock(ctx, ref)
	return nil, false, err
}

// GetStoredBlock reports the block unavailable, naming it for a reader that
// stopped at it.
func (startingPeers) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return nil, &block.UnavailableError{Ref: ref, Cause: errP2PStarting}
}

// errP2PStarting is the cause of a read startingPeers reports unavailable.
var errP2PStarting = errors.New("P2P sync is starting")

// GetStoredBlockBatch reports each block unavailable.
func (p startingPeers) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	for i, ref := range refs {
		_, err := p.GetStoredBlock(ctx, ref)
		if err := fn(i, nil, err); err != nil {
			return err
		}
	}
	return nil
}

// StatBlock reports the block unavailable as GetStoredBlock does.
func (p startingPeers) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	_, err := p.GetStoredBlock(ctx, ref)
	return nil, err
}

// returningPeers is the peer store while P2P sync restarts: each read waits
// for the next lifecycle's store, then reads it. Other calls answer as an
// empty store.
type returningPeers struct {
	block.NopStoreOps
	// peers waits for the bucket's store.
	peers peerStores
	// bucketID is the bucket.
	bucketID string
}

// BeginReadOperation returns the store itself.
func (p *returningPeers) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return p, func() {}, nil
}

// GetBlock reads the block and its data as GetStoredBlock does.
func (p *returningPeers) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	blk, err := p.GetStoredBlock(ctx, ref)
	if blk == nil || err != nil {
		return nil, false, err
	}
	return blk.Data, true, nil
}

// GetStoredBlock waits for the peers, then reads the block and its refs. A
// wait that ends with ctx fails with dex_solicit.ErrNoPeerSession, and a wait
// that ends because auto-start found P2P sync unneeded misses. Only a
// block.WithWaitingRead read waits for a lifecycle: any other read reports
// the block unavailable at once, as the solicit store does with no session.
func (p *returningPeers) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Report a foreground read unavailable without waiting for the peers.
	if !block.IsWaitingRead(ctx) {
		return nil, &block.UnavailableError{Ref: ref, Cause: dex_solicit.ErrNoPeerSession}
	}

	// Wait for the next lifecycle's store and read from it.
	store := p.peers.WaitStore(ctx, p.bucketID)
	if store == nil {
		if ctx.Err() == nil {
			return nil, nil
		}
		return nil, noPeersErr(ctx)
	}
	return store.GetStoredBlock(ctx, ref)
}

// noPeersErr is the failure of a wait for peers that ended with ctx, which
// still matches ctx's own error.
func noPeersErr(ctx context.Context) error {
	return fmt.Errorf("%w: %w", dex_solicit.ErrNoPeerSession, context.Cause(ctx))
}

// BeginReadOperation opens a read scope on the peers that keeps the miss log
// and the read bound. The embedded store's own method would return the bare
// peer scope, whose reads wait for a peer session indefinitely.
func (p *peerMissLog) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	scoped, release, err := p.StoreOps.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &peerMissLog{StoreOps: scoped, le: p.le, misses: p.misses, counts: p.counts, unserved: p.unserved}, release, nil
}

// GetBlock logs the miss and reads the block from peers.
func (p *peerMissLog) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	blk, err := p.GetStoredBlock(ctx, ref)
	if blk == nil || err != nil {
		return nil, false, err
	}
	return blk.Data, true, nil
}

// GetStoredBlock logs the miss and reads the block and its refs from peers,
// asking again after a failure until peerReadLimit, as SetPeerReadWait
// describes. A read racing a paused backend logs nothing and misses at once
// with no peer connected, as peerMissLog describes.
func (p *peerMissLog) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	switch {
	case !racingBackend(ctx):
		p.logMiss(ref)
	case !peersConnected(p.StoreOps):
		return nil, nil
	}
	return readPeers(ctx, p.le, p.StoreOps, ref, p.counts, p.unserved)
}

// GetStoredBlockBatch reads each block through GetStoredBlock, since each peer
// read logs its own miss and retries alone.
func (p *peerMissLog) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	return block.GetStoredBlockEach(ctx, p, refs, fn)
}

// peerPresence is a peer store that reports whether a peer is connected.
type peerPresence interface {
	// HasPeerSession reports whether a peer session is open now.
	HasPeerSession() bool
}

// peersConnected reports whether store has a peer to ask now. returningPeers
// has none while P2P sync restarts, and a store that cannot tell may have one.
func peersConnected(store block.StoreOps) bool {
	switch s := store.(type) {
	case *returningPeers:
		return false
	case peerPresence:
		return s.HasPeerSession()
	default:
		return true
	}
}

// readPeers asks the peers in store for ref until one answers, or
// peerReadLimit ends, and counts the outcome once in counts, which may be nil.
// A read that failed while its caller still waited warns through le, once per
// block, as warnPeerFailed describes. A read that failed only because peers
// refused the block, as peerRefused proves, is remembered in unserved, which
// may be nil, and a read of a ref unserved holds fails with
// block.ErrUnavailable at once, asks no peer and counts as remembered instead.
// A failed exchange, a missing session or a timeout in any attempt leaves the
// ref unremembered, so a blip to a peer costs no more than the read it failed.
func readPeers(
	ctx context.Context,
	le *logrus.Entry,
	store block.StoreOps,
	ref *block.BlockRef,
	counts *peerReadCounts,
	unserved *unservedRefs,
) (blk *block.StoredBlock, err error) {
	// Answer a ref the peers recently refused from memory.
	key := ref.MarshalString()
	if unserved.holds(key, time.Now()) {
		counts.recordRemembered()
		return nil, fmt.Errorf("%w: block %s recently refused by the peers", block.ErrUnavailable, key)
	}

	// Count the read's outcome once it ends, warn of a failure and remember
	// a block the peers refused.
	cause := peerTimeout
	refused, unproven := false, false
	defer func() {
		switch {
		case err == nil:
			counts.record(ref, blk)
		case ctx.Err() != nil:
			counts.recordCanceled()
		default:
			counts.recordFailed(cause)
			warnPeerFailed(le, ref, cause)
			if refused && !unproven {
				unserved.remember(key, time.Now())
			}
		}
	}()

	// Ask the peers until one answers, or the bound ends. A timeout keeps
	// the cause an earlier attempt found, and an attempt the bound cut off
	// neither proves nor disproves a refusal.
	readCtx, cancel := withStallBound(ctx, peerReadLimit(), store)
	defer cancel()
	pause := peerReadPauseMin
	for {
		blk, err := store.GetStoredBlock(readCtx, ref)
		if err != nil {
			if c := peerFailCause(err); c != peerTimeout {
				cause = c
			}
			switch {
			case peerRefused(err):
				refused = true
			case readCtx.Err() == nil:
				unproven = true
			}
		}
		// A corrupt answer is deterministic: asking again returns the same bytes.
		if err == nil || readCtx.Err() != nil || errors.Is(err, block.ErrBlockCorrupt) {
			return blk, peerReadErr(ctx, readCtx, ref, err)
		}

		// A foreground read ends once no session is open, since the peer
		// store would report the block unavailable again at once. Only a
		// block.WithWaitingRead read asks again for a peer to connect.
		if !block.IsWaitingRead(ctx) && !peersConnected(store) {
			return nil, peerReadErr(ctx, readCtx, ref, err)
		}

		// A failed read asks again after a pause.
		select {
		case <-readCtx.Done():
			return nil, peerReadErr(ctx, readCtx, ref, err)
		//gostyle:timer backoff
		case <-time.After(pause):
		}
		pause = min(pause*2, peerReadPauseMax)
	}
}

// progressStore is a peer store that measures how many bytes arrive toward
// each read.
type progressStore interface {
	// WithReadProgress returns ctx carrying a new read's progress, and a func
	// returning the bytes delivered toward that read so far. The count stops
	// once a peer refuses the read.
	WithReadProgress(ctx context.Context) (context.Context, func() uint64)
}

// stallBound ends a read from a progressStore once limit passes with no byte
// arriving toward it. Each check compares the read's progress with the count
// the check before saw, and waits limit again while the count grew. Progress
// counts the bytes of the answers queued ahead of the read's own in a peer's
// session, so the read outlasts the bound while its answer moves forward. A
// read a peer refused counts nothing more, so it ends at its next check.
type stallBound struct {
	// ctx is the bounded context, and cancel ends it.
	ctx    context.Context
	cancel context.CancelFunc
	// limit is the longest wait with nothing arriving.
	limit time.Duration
	// received returns the read's progress.
	received func() uint64
	// last is the count the previous check saw. Only the checks touch it
	// after construction, each started by the one before.
	last uint64
	// timer is the pending check.
	timer atomic.Pointer[time.Timer]
}

// withStallBound returns ctx bounded as stallBound describes, and the cancel
// that ends it. A store that measures no progress bounds the whole read at
// limit.
func withStallBound(ctx context.Context, limit time.Duration, store block.StoreOps) (context.Context, context.CancelFunc) {
	// A store that measures no progress bounds the whole read.
	ps, ok := store.(progressStore)
	if !ok {
		return context.WithTimeout(ctx, limit)
	}

	// Check for arrivals each time limit passes.
	ctx, progress := ps.WithReadProgress(ctx)
	b := &stallBound{limit: limit, received: progress, last: progress()}
	b.ctx, b.cancel = context.WithCancel(ctx)
	b.timer.Store(time.AfterFunc(limit, b.check))
	return b.ctx, func() {
		b.cancel()
		b.timer.Load().Stop()
	}
}

// check ends the read when nothing arrived toward it since the last check,
// and otherwise waits limit again.
func (b *stallBound) check() {
	if b.ctx.Err() != nil {
		return
	}
	if n := b.received(); n != b.last {
		b.last = n
		b.timer.Store(time.AfterFunc(b.limit, b.check))
		return
	}
	b.cancel()
}

// peerReadCounts counts a placed store's peer reads by outcome, and the
// blocks they filled.
type peerReadCounts struct {
	// served counts the reads a peer served the block to.
	served atomic.Uint64
	// notHeld counts the reads every peer asked answered it lacks the block.
	notHeld atomic.Uint64
	// failed counts the reads that failed while their caller waited, by
	// peerCause.
	failed [peerCauseCount]atomic.Uint64
	// canceled counts the reads whose caller went away first, which say
	// nothing of the peers.
	canceled atomic.Uint64
	// remembered counts the reads answered unavailable from the memory of
	// a recent peer error, which asked no peer.
	remembered atomic.Uint64
	// filled counts the blocks a peer served that filled the local store.
	filled atomic.Uint64
	// classes counts the served blocks by peerClass.
	classes [peerClassCount]atomic.Uint64
	// queue takes the served blocks to classify, or is nil when the
	// placement classifies none.
	queue chan *block.BlockRef
}

// record counts one peer read of ref that ended without an error, and hands a
// served block to the classifier. The peer store reports a block every peer
// lacks as no block and no error.
func (c *peerReadCounts) record(ref *block.BlockRef, blk *block.StoredBlock) {
	switch {
	case c == nil:
	case blk != nil:
		c.served.Add(1)
		c.classify(ref)
	default:
		c.notHeld.Add(1)
	}
}

// recordFailed counts one peer read that failed while its caller waited.
func (c *peerReadCounts) recordFailed(cause peerCause) {
	if c != nil {
		c.failed[cause].Add(1)
	}
}

// recordCanceled counts one peer read whose caller went away first.
func (c *peerReadCounts) recordCanceled() {
	if c != nil {
		c.canceled.Add(1)
	}
}

// recordRemembered counts one read answered from the memory of a recent peer
// error.
func (c *peerReadCounts) recordRemembered() {
	if c != nil {
		c.remembered.Add(1)
	}
}

// GetBlockExists reports every block missing. Peers are a read source only:
// existence is a question about the stores this placement holds, and a write or
// a copy that asks it must never wait on, or fail with, a peer exchange. The
// missing-block answer is the answer returningPeers gives while the peers are
// away.
func (p *peerMissLog) GetBlockExists(context.Context, *block.BlockRef) (bool, error) {
	return false, nil
}

// GetBlockExistsBatch reports every block missing, as GetBlockExists does.
func (p *peerMissLog) GetBlockExistsBatch(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
	return make([]bool, len(refs)), nil
}

// StatBlock reads the block from peers within the bound, as GetStoredBlock
// does, since the peer store's own stat reads the whole block unbounded.
func (p *peerMissLog) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	blk, err := p.GetStoredBlock(ctx, ref)
	if blk == nil || err != nil {
		return nil, err
	}
	return &block.BlockStat{Ref: ref, Size: int64(len(blk.Data))}, nil
}

// peerReadErr reports a peer read of ref that failed or outlived its bound
// readCtx, while the caller's ctx is still live, as block.ErrUnavailable
// identifying ref, so the reader learns which block no peer served. A read
// that outlived its bound keeps its last failure as text only: the failure is
// often the bound's own deadline or cancellation, which must not read as the
// caller's, and wraps errPeerStalled. An error that already is
// block.ErrUnavailable comes from the peer store and identifies the block.
func peerReadErr(ctx, readCtx context.Context, ref *block.BlockRef, err error) error {
	switch {
	case err == nil, ctx.Err() != nil:
		return err
	case readCtx.Err() != nil:
		return fmt.Errorf("%w: no peer served block %s: %w for %v: %v", block.ErrUnavailable, ref.MarshalString(), errPeerStalled, peerReadLimit(), err)
	case errors.Is(err, block.ErrUnavailable), errors.Is(err, block.ErrBlockCorrupt):
		return err
	default:
		return fmt.Errorf("%w: peer read of block %s: %w", block.ErrUnavailable, ref.MarshalString(), err)
	}
}

// logMiss counts ref reaching the peers and reports the count once per
// peerMissReport.
func (p *peerMissLog) logMiss(ref *block.BlockRef) {
	// Count the miss and take the count when a report is due.
	m := p.misses
	m.mtx.Lock()
	m.n++
	now := time.Now()
	if now.Sub(m.last) < peerMissReport {
		m.mtx.Unlock()
		return
	}
	n := m.n
	m.n, m.last = 0, now
	m.mtx.Unlock()

	// Report the count with the latest ref.
	p.le.WithField("ref", ref.MarshalString()).WithField("misses", n).
		Warn("blocks missing from the local store, the backend and the fallback; asking peers")
}
