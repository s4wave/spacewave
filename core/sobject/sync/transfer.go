package sobject_sync

import (
	"os"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_stateindex "github.com/s4wave/spacewave/core/sobject/stateindex"
	"github.com/s4wave/spacewave/net/protocol"
)

// TransferProtocolID is the protocol ID of the content-addressed state
// transfer. Its head names the state by its index descriptor, and the
// receiver fetches by hash, in byte ranges, only the index nodes and records
// its held state lacks, so a state is not bounded by one frame.
const TransferProtocolID = protocol.ID("alpha/so-sync/3")

// ProtocolsEnv selects the protocols each SOSync offers: "2,3", the default,
// offers both protocols; "2" offers only SyncProtocolID; "3" offers only
// TransferProtocolID. Offers pair only on equal protocol IDs, so a peer that
// offers only "3" does not sync with a peer that offers only "2", and two
// peers that offer both converge to TransferProtocolID. Any other value
// selects the default.
const ProtocolsEnv = "SPACEWAVE_SOSYNC_PROTOCOLS"

// errYielded ends a SyncProtocolID stream whose peer runs a TransferProtocolID
// stream.
var errYielded = errors.New("stream yielded to the transfer protocol")

// syncProtocolsValue is ProtocolsEnv as read once, here, at startup.
var syncProtocolsValue = os.Getenv(ProtocolsEnv)

// syncProtocols are the protocols each SOSync offers, selected by
// syncProtocolsValue, and syncProtocolsKnown reports whether the value was
// one ProtocolsEnv names.
var syncProtocols, syncProtocolsKnown = selectProtocols(syncProtocolsValue)

// logProtocols logs the selected protocols once per process.
var logProtocols sync.Once

// selectProtocols returns the protocols value selects, and whether value is
// one ProtocolsEnv names rather than an unknown value that selects the
// default.
func selectProtocols(value string) ([]protocol.ID, bool) {
	switch value {
	case "2":
		return []protocol.ID{SyncProtocolID}, true
	case "3":
		return []protocol.ID{TransferProtocolID}, true
	case "", "2,3":
		return []protocol.ID{SyncProtocolID, TransferProtocolID}, true
	}
	return []protocol.ID{SyncProtocolID, TransferProtocolID}, false
}

const (
	// syncChunkBytes is the most bytes of one piece a request asks for, so a
	// large record arrives in ranges each well within one frame.
	syncChunkBytes = 1024 * 1024
	// maxOpenPieces bounds the pieces a receiver has requested and not
	// completed, and the requests a sender queues. A receiver keeps one
	// request outstanding per open piece.
	maxOpenPieces = 64
)

// offers is the offers of every selected protocol to one remote.
type offers []directive.Reference

// Release withdraws every offer.
func (o offers) Release() {
	for _, ref := range o {
		ref.Release()
	}
}

// stateMemo memoizes a value computed from the most recent state it was asked
// for. Watched states are immutable once published, so the pointer identifies
// the value, and the streams of one host share each value.
type stateMemo[T any] struct {
	// mtx guards state and value, and holds concurrent callers for one
	// computation.
	mtx sync.Mutex
	// state is the last state computed from.
	state *sobject.SOState
	// value was computed from state. Callers must not modify it.
	value T
}

// get returns compute's value for state, computing it only when state differs
// from the last state. compute also takes the last state's value, or the zero
// value before the first, to reuse what the two states share.
func (m *stateMemo[T]) get(state *sobject.SOState, compute func(last T, state *sobject.SOState) (T, error)) (T, error) {
	// Reuse the value of the same state.
	m.mtx.Lock()
	defer m.mtx.Unlock()
	if state != nil && state == m.state {
		return m.value, nil
	}

	// Compute the value of the new state and remember it.
	value, err := compute(m.value, state)
	if err != nil {
		var zero T
		return zero, err
	}
	m.state, m.value = state, value
	return value, nil
}

// DescriptorHash returns the digest a peer advertises under
// TransferProtocolID for state, a state of the shared object soID: the hash of
// its index descriptor. StateHash is the digest for SyncProtocolID.
func DescriptorHash(soID string, state *sobject.SOState) ([]byte, error) {
	index, err := nextIndex(sobject_stateindex.Empty(soID), state)
	if err != nil {
		return nil, err
	}
	root := index.Root()
	return root[:], nil
}

// nextIndex indexes state, a later state of the object last indexes. Like the
// sync digest, it requires a resolvable config history.
func nextIndex(last *sobject_stateindex.Index, state *sobject.SOState) (*sobject_stateindex.Index, error) {
	if len(state.GetConfig().GetConfigChainHash()) == 0 {
		return nil, sobject.ErrConfigHistoryUnavailable
	}
	return last.Next(state)
}

// stateIndex returns the index of state, building it only when state differs
// from the last state asked for.
func (s *SOSync) stateIndex(state *sobject.SOState) (*sobject_stateindex.Index, error) {
	return s.index.get(state, s.buildIndex)
}

// buildIndex indexes state from last, the index of the last state asked for,
// or nil before the first.
func (s *SOSync) buildIndex(last *sobject_stateindex.Index, state *sobject.SOState) (*sobject_stateindex.Index, error) {
	if last == nil {
		last = sobject_stateindex.Empty(s.soID)
	}
	return nextIndex(last, state)
}

// pieceFetch fetches the pieces of one advertised state that the receiver
// lacks, for one pinned head under TransferProtocolID. It requests each piece
// the Walk wants in ranges of syncChunkBytes, one range of a piece at a time,
// and hands each complete piece to the Walk, which checks it against its hash
// before staging it. Every byte it holds is bounded: the open pieces by the
// room they reserved in the Staging, and their count by maxOpenPieces. Only
// the exchange loop uses it.
type pieceFetch struct {
	// revision is the pinned head's revision, which every request carries.
	revision uint64
	// walk names the wanted pieces and assembles the candidate.
	walk *sobject_stateindex.Walk
	// staging holds the fetched pieces, shared with the object's other
	// transfers.
	staging *sobject_stateindex.Staging
	// open holds each requested piece that is not complete.
	open map[sobject_stateindex.Hash]*sobject_stateindex.Range
	// reserved is the total size of the open pieces whose first range
	// arrived.
	reserved uint64
	// pending holds the open pieces whose next range is not requested.
	pending []sobject_stateindex.Hash
}

// newPieceFetch starts fetching the state root names for the head at
// revision, against held, the index of the receiver's state.
func newPieceFetch(revision uint64, root []byte, held *sobject_stateindex.Index, staging *sobject_stateindex.Staging) (*pieceFetch, error) {
	walk, err := sobject_stateindex.NewWalk(sobject_stateindex.Hash(root), held, staging)
	if err != nil {
		return nil, err
	}
	return &pieceFetch{
		revision: revision,
		walk:     walk,
		staging:  staging,
		open:     make(map[sobject_stateindex.Hash]*sobject_stateindex.Range),
	}, nil
}

// nextRequest returns the next range request, continuing an open piece
// before opening another, or nil when nothing more can be requested yet.
func (f *pieceFetch) nextRequest() *SOSyncMessage {
	// Continue an open piece, or open the next wanted piece.
	var h sobject_stateindex.Hash
	var offset uint64
	if len(f.pending) != 0 {
		h, f.pending = f.pending[0], f.pending[1:]
		offset = f.open[h].Next()
	} else {
		var ok bool
		if len(f.open) >= maxOpenPieces {
			return nil
		}
		if h, ok = f.walk.Next(); !ok {
			return nil
		}
		f.open[h] = &sobject_stateindex.Range{}
	}

	// Ask for one range of it.
	return &SOSyncMessage{Body: &SOSyncMessage_PieceRequest{PieceRequest: &SOSyncPieceRequest{
		Revision: f.revision, Hash: h[:], Offset: offset, Length: syncChunkBytes,
	}}}
}

// receive accepts one range of a requested piece, and hands the piece to the
// walk once complete. A range nobody requested, or one that does not
// continue its piece, is a protocol error, and so is a complete piece that
// does not match its hash. It returns ErrStateTooLarge when the Staging has
// no room for the piece even after dropping other transfers' pieces.
func (f *pieceFetch) receive(piece *SOSyncPiece) error {
	// Find the requested piece the range belongs to.
	var h sobject_stateindex.Hash
	if piece.GetRevision() != f.revision || len(piece.GetHash()) != len(h) {
		return errors.New("piece does not answer a request")
	}
	h = sobject_stateindex.Hash(piece.GetHash())
	r, ok := f.open[h]
	if !ok || slices.Contains(f.pending, h) || len(piece.GetData()) > syncChunkBytes {
		return errors.New("piece does not answer a request")
	}

	// Reserve the whole piece in the Staging on its first range.
	first := r.Next() == 0
	var limit uint64
	if first {
		room, err := f.room(piece.GetTotalSize())
		if err != nil {
			return err
		}
		limit = room
	}

	// Append the range, then request the next one or take the piece.
	done, err := r.Add(piece.GetOffset(), piece.GetTotalSize(), piece.GetData(), limit)
	if err != nil {
		return err
	}
	if first {
		f.reserved += r.Total()
	}
	if !done {
		f.pending = append(f.pending, h)
		return nil
	}
	delete(f.open, h)
	f.reserved -= r.Total()
	return f.add(h, r.Bytes())
}

// room returns the bytes the Staging can still reserve for an open piece,
// dropping the pieces of other transfers when size does not fit.
func (f *pieceFetch) room(size uint64) (uint64, error) {
	// Use the room left beside the pieces already reserved.
	if room := f.free(); size <= room {
		return room, nil
	}

	// Keep only this transfer's pieces, then check again.
	f.staging.Retain(f.walk.Fetched)
	room := f.free()
	if size > room {
		return 0, errors.Wrapf(sobject.ErrStateTooLarge, "piece of %d bytes exceeds the room staged state has left", size)
	}
	return room, nil
}

// free returns the bytes the Staging has left beside the open pieces.
func (f *pieceFetch) free() uint64 {
	// Take the Staging's room, less the open pieces' reservations.
	room := f.staging.Room()
	if room <= 0 {
		return 0
	}
	free := uint64(room)
	if free <= f.reserved {
		return 0
	}
	return free - f.reserved
}

// add hands a complete piece to the walk, dropping the pieces of other
// transfers once when the Staging is full.
func (f *pieceFetch) add(h sobject_stateindex.Hash, data []byte) error {
	err := f.walk.Add(h, data)
	if errors.Is(err, sobject_stateindex.ErrStagingFull) {
		f.staging.Retain(f.walk.Fetched)
		err = f.walk.Add(h, data)
	}
	if errors.Is(err, sobject_stateindex.ErrStagingFull) {
		return errors.Wrap(sobject.ErrStateTooLarge, err.Error())
	}
	return err
}

// done reports whether the walk has every piece.
func (f *pieceFetch) done() bool {
	return f.walk.Done()
}

// assemble returns the fetched state as an unverified candidate once done.
func (f *pieceFetch) assemble() (*sobject.SOState, error) {
	return f.walk.Assemble()
}

// release drops this transfer's pieces from the Staging, once its candidate
// committed, was declined or was refused. A transfer that ends any other way
// leaves them staged, so the next transfer resumes from them.
func (f *pieceFetch) release() {
	f.staging.Retain(func(h sobject_stateindex.Hash) bool { return !f.walk.Fetched(h) })
}

// pieceServe serves the piece requests for the state a sender pinned at one
// revision under TransferProtocolID. It serves only pieces of that state's
// index, one range per writer handoff. Only the exchange loop uses it.
type pieceServe struct {
	// revision is the pinned advertisement's revision.
	revision uint64
	// index is the pinned state's index.
	index *sobject_stateindex.Index
	// queue holds the requests not yet served, in arrival order.
	queue []*SOSyncPieceRequest
	// hash names the last piece encoded, and data is its encoding, so the
	// ranges of one large record encode it once.
	hash sobject_stateindex.Hash
	// data is the encoding of the piece hash names, or nil.
	data []byte
}

// request queues a piece request. A request for another revision or for a
// piece the pinned state lacks, an empty or oversized range, or a request
// past maxOpenPieces queued, is a protocol error.
func (p *pieceServe) request(request *SOSyncPieceRequest) error {
	// Accept only a bounded range of a piece of the pinned state, within the
	// queue bound.
	var h sobject_stateindex.Hash
	if request.GetRevision() != p.revision || len(request.GetHash()) != len(h) ||
		request.GetLength() == 0 || request.GetLength() > syncChunkBytes {
		return errors.New("invalid piece request")
	}
	if !p.index.Has(sobject_stateindex.Hash(request.GetHash())) {
		return errors.New("piece request names a piece outside the advertised state")
	}
	if len(p.queue) >= maxOpenPieces {
		return errors.New("too many piece requests")
	}
	p.queue = append(p.queue, request)
	return nil
}

// next returns the range the oldest queued request asks for, or nil when
// none is queued. A range starting past the piece is a protocol error.
func (p *pieceServe) next() (*SOSyncMessage, error) {
	// Take the oldest request and encode its piece, reusing the last one.
	if len(p.queue) == 0 {
		return nil, nil
	}
	request := p.queue[0]
	p.queue = p.queue[1:]
	h := sobject_stateindex.Hash(request.GetHash())
	if p.data == nil || h != p.hash {
		data, _, err := p.index.Get(h)
		if err != nil {
			return nil, err
		}
		p.hash, p.data = h, data
	}

	// Answer with the requested range of it.
	size := uint64(len(p.data))
	offset := request.GetOffset()
	if offset > size {
		return nil, errors.New("piece request starts past its piece")
	}
	end := offset + min(uint64(request.GetLength()), size-offset)
	return &SOSyncMessage{Body: &SOSyncMessage_Piece{Piece: &SOSyncPiece{
		Revision: p.revision, Hash: h[:], TotalSize: size, Offset: offset, Data: p.data[offset:end],
	}}}, nil
}

// _ is a type assertion.
var _ directive.Reference = offers(nil)
