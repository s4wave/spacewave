package provider_spacewave

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_stateindex "github.com/s4wave/spacewave/core/sobject/stateindex"
)

const (
	// statePiecesRanges bounds the ranges one state pieces request asks for.
	// The server answers in request order up to its size bound, so asking for
	// more than one response carries costs only request bytes.
	statePiecesRanges = 256
	// stateReadAttempts bounds the reads of a state that keeps changing
	// while its pieces are fetched.
	stateReadAttempts = 3
)

// soStatePath returns the path of the state read of soID above since, asking
// for a paged read when paged is set.
func soStatePath(soID string, since uint64, paged bool) string {
	// Hint the last seen sequence and ask for the paged form.
	q := url.Values{}
	if since > 0 {
		q.Set("since", strconv.FormatUint(since, 10))
	}
	if paged {
		q.Set("paged", "1")
	}

	// Address the state with the query, if any.
	p := path.Join("/api/sobject", soID, "state")
	if len(q) == 0 {
		return p
	}
	return p + "?" + q.Encode()
}

// ReadSOState reads the state of shared object soID above since, decoded, as
// a snapshot or a delta. It asks for a paged read, so a state too large for
// one response arrives as its index: ReadSOState fetches the state's pieces,
// checks each against the hash that named it, and returns the assembled
// snapshot with the index's invites. The assembled state is exactly the one
// the index names; the caller verifies it as it verifies any snapshot. When
// the state changes during the fetch, it reads the state again. reason tags
// the fan-out origin.
func (c *SessionClient) ReadSOState(ctx context.Context, soID string, since uint64, reason SeedReason) (*api.SOStateMessage, error) {
	for attempt := 1; ; attempt++ {
		// Read the state, or the index of a large one.
		data, err := c.doGet(ctx, soStatePath(soID, since, true), reason)
		if err != nil {
			return nil, errors.Wrap(err, "get so state")
		}
		msg := &api.SOStateMessage{}
		if err := msg.UnmarshalVT(data); err != nil {
			return nil, errors.Wrap(err, "unmarshal SOStateMessage")
		}
		index := msg.GetIndex()
		if index == nil {
			return msg, checkSOStateMessage(msg)
		}

		// Fetch a large state in pieces, reading again when it changed.
		state, err := c.readStatePieces(ctx, soID, index.GetRoot(), reason)
		if err != nil {
			if IsCloudErrorStatus(err, http.StatusConflict) && attempt < stateReadAttempts {
				continue
			}
			return nil, errors.Wrap(err, "read so state pieces")
		}
		state.Invites = index.GetInvites()
		msg.Content = &api.SOStateMessage_Snapshot{Snapshot: state}
		return msg, nil
	}
}

// readStatePieces fetches the pieces of the state of soID that root names and
// assembles it. Every byte it holds is bounded by sobject.MaxStateBytes: the
// complete pieces by the Staging, and the incomplete ones by the room each
// reserved in it on its first range.
func (c *SessionClient) readStatePieces(ctx context.Context, soID string, rootHash []byte, reason SeedReason) (*sobject.SOState, error) {
	// Walk the state from nothing held.
	var root sobject_stateindex.Hash
	if len(rootHash) != len(root) {
		return nil, errors.New("state index root has the wrong length")
	}
	root = sobject_stateindex.Hash(rootHash)
	staging := sobject_stateindex.NewStaging(sobject.MaxStateBytes)
	walk, err := sobject_stateindex.NewWalk(root, sobject_stateindex.Empty(soID), staging)
	if err != nil {
		return nil, err
	}

	// Request the wanted pieces until the walk lacks nothing.
	f := &pieceRead{walk: walk, staging: staging, open: make(map[sobject_stateindex.Hash]*sobject_stateindex.Range)}
	p := path.Join("/api/sobject", soID, "state-pieces")
	for !walk.Done() {
		req := f.request(root)
		if len(req.GetRanges()) == 0 {
			return nil, errors.New("state walk is not done but wants nothing")
		}
		resp := &api.SOStatePiecesResponse{}
		if err := c.postMessage(ctx, p, req, resp, reason); err != nil {
			return nil, err
		}
		if err := f.receive(resp); err != nil {
			return nil, err
		}
	}
	return walk.Assemble()
}

// pieceRead is the progress of one readStatePieces: the pieces requested and
// not yet complete, in request order. It is not safe for concurrent use.
type pieceRead struct {
	// walk names the wanted pieces and assembles the state.
	walk *sobject_stateindex.Walk
	// staging holds the complete pieces.
	staging *sobject_stateindex.Staging
	// open holds each requested piece that is not complete.
	open map[sobject_stateindex.Hash]*sobject_stateindex.Range
	// order holds the open pieces in request order.
	order []sobject_stateindex.Hash
	// reserved is the total size of the open pieces whose first range
	// arrived.
	reserved uint64
}

// request asks for each open piece from where it stopped, then for newly
// wanted pieces, up to statePiecesRanges ranges.
func (f *pieceRead) request(root sobject_stateindex.Hash) *api.SOStatePiecesRequest {
	// Continue the open pieces.
	req := &api.SOStatePiecesRequest{Root: root[:]}
	for _, h := range f.order {
		req.Ranges = append(req.Ranges, &api.SOStatePieceRange{Hash: h[:], Offset: f.open[h].Next()})
	}

	// Open the next wanted pieces.
	for len(req.Ranges) < statePiecesRanges {
		h, ok := f.walk.Next()
		if !ok {
			break
		}
		f.open[h] = &sobject_stateindex.Range{}
		f.order = append(f.order, h)
		req.Ranges = append(req.Ranges, &api.SOStatePieceRange{Hash: h[:]})
	}
	return req
}

// receive takes each answered range, and hands each piece it completes to the
// walk, which checks it against its hash. A range for a piece not open, or
// one that does not continue its piece, is refused, so every response either
// advances the read or ends it.
func (f *pieceRead) receive(resp *api.SOStatePiecesResponse) error {
	// Refuse a response that answers nothing.
	if len(resp.GetPieces()) == 0 {
		return errors.New("state pieces response answers no range")
	}
	for _, piece := range resp.GetPieces() {
		// Find the open piece the range continues.
		var h sobject_stateindex.Hash
		if len(piece.GetHash()) != len(h) {
			return errors.New("state piece hash has the wrong length")
		}
		h = sobject_stateindex.Hash(piece.GetHash())
		r, ok := f.open[h]
		if !ok {
			return errors.New("state piece was not requested")
		}

		// Append it, reserving the whole piece in the Staging on its first
		// range.
		first := r.Total() == 0
		var limit uint64
		if room := uint64(max(f.staging.Room(), 0)); first && room > f.reserved {
			limit = room - f.reserved
		}
		done, err := r.Add(piece.GetOffset(), piece.GetTotalSize(), piece.GetData(), limit)
		if err != nil {
			return err
		}
		if !done {
			if first {
				f.reserved += r.Total()
			}
			continue
		}

		// Hand the complete piece to the walk.
		if !first {
			f.reserved -= r.Total()
		}
		delete(f.open, h)
		if err := f.walk.Add(h, r.Bytes()); err != nil {
			return err
		}
	}

	// Keep only the pieces still open.
	f.order = slices.DeleteFunc(f.order, func(h sobject_stateindex.Hash) bool {
		_, ok := f.open[h]
		return !ok
	})
	return nil
}
