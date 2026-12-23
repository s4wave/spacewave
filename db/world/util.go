package world

import (
	"context"

	"github.com/cespare/xxhash/v2"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
)

// ExecTransaction runs cb in a transaction and commits it when write is set
// and cb succeeds. When another writer moves the World head or the storage
// snapshot becomes invalid, it replays cb in a fresh transaction, up to
// maxEngineWorldStateTries more times. cb must be safe to replay: it must
// create or reset its per-attempt state and perform no external effects.
// Every attempt of a write spends one WriteBudget. A write refused
// maxForkedTries times holds the writer from open, so no other write can
// refuse it again.
func ExecTransaction(
	ctx context.Context,
	eng Engine,
	write bool,
	cb func(ctx context.Context, wtx WorldState) error,
) error {
	// Replay the complete attempt while the failure permits a fresh transaction.
	ctx, budget := withWrite(ctx, write)
	var err error
	for try := range maxEngineWorldStateTries + 1 {
		if err = ctx.Err(); err != nil {
			return err
		}
		var retry bool
		if retry, err = replayWorldOp(budget, execTransaction(openTry(ctx, write, try), ctx, eng, write, cb)); !retry {
			return err
		}
	}
	return err
}

// ExecTransactionOnce runs one transaction attempt and returns its outcome
// without replaying cb. Use it for immutable prepared payloads whose caller
// must rebuild after supersession. A caller that does rebuild says so with
// WithReruns. The attempt spends one WriteBudget.
func ExecTransactionOnce(
	ctx context.Context,
	eng Engine,
	write bool,
	cb func(ctx context.Context, wtx WorldState) error,
) error {
	// Preserve the caller's budget and refuse cancellation before opening.
	ctx, _ = withWrite(ctx, write)
	if err := ctx.Err(); err != nil {
		return err
	}

	// Keep the caller's mark from the writes cb opens itself.
	cbCtx := ctx
	if write && Reruns(ctx) {
		cbCtx = WithReruns(ctx, false)
	}
	return execTransaction(ctx, cbCtx, eng, write, cb)
}

// execTransaction opens one transaction with openCtx, runs cb in it with ctx
// and commits a write with ctx.
func execTransaction(
	openCtx, ctx context.Context,
	eng Engine,
	write bool,
	cb func(ctx context.Context, wtx WorldState) error,
) error {
	// Open the attempt's transaction.
	wtx, err := eng.NewTransaction(openCtx, write)
	if err != nil {
		return err
	}
	defer wtx.Discard()

	// Run the callback, then commit a write.
	if err := cb(ctx, wtx); err != nil {
		return err
	}
	if !write {
		return nil
	}
	return wtx.Commit(ctx)
}

// AssertObjectRev asserts that an object is at a given rev.
func AssertObjectRev(ctx context.Context, obj ObjectState, expected uint64) error {
	_, rev, err := obj.GetRootRef(ctx)
	if err == nil && rev != expected {
		err = errors.Wrapf(ErrUnexpectedRev, "expected %d got %d", expected, rev)
	}
	return err
}

// LookupRootRef gets an object and returns its root reference and rev.
//
// If not found, returns nil, 0, nil.
func LookupRootRef(ctx context.Context, eng Engine, key string) (*bucket.ObjectRef, uint64, error) {
	// Open a read transaction for the object root lookup.
	stx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		return nil, 0, err
	}
	defer stx.Discard()

	// Acquire the object state and release it after reading its root.
	obj, found, err := stx.GetObject(ctx, key)
	defer ReleaseObjectState(obj)
	if err != nil {
		return nil, 0, err
	}

	// Return an empty root when the object key is absent.
	if !found {
		return nil, 0, nil
	}
	return obj.GetRootRef(ctx)
}

// LookupObject looks up & unmarshals an object from the world.
func LookupObject[T any, PT block.Ptr[T]](
	ctx context.Context,
	ws WorldState,
	objKey string,
) (out PT, objRef ObjectState, err error) {
	// Acquire the object state that supplies the requested body.
	obj, err := MustGetObject(ctx, ws, objKey)
	if err != nil {
		ReleaseObjectState(obj)
		return out, nil, err
	}

	// Decode the acquired object body and release its state on failure.
	_, _, err = AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		out, err = block.UnmarshalBlock[T, PT](ctx, bcs)
		return err
	})
	if err != nil {
		ReleaseObjectState(obj)
		obj = nil
	}
	return out, obj, err
}

// releasableObjectState is an ObjectState that holds resources until released.
type releasableObjectState interface {
	// Release releases the object state.
	Release()
}

// ReleaseObjectState calls Release on obj when the ObjectState implementation
// has a Release method.
func ReleaseObjectState(obj ObjectState) {
	if obj == nil {
		return
	}
	if releasable, ok := obj.(releasableObjectState); ok {
		releasable.Release()
	}
}

// LookupObjectBody looks up and unmarshals an object without returning the
// object-state handle.
func LookupObjectBody[T any, PT block.Ptr[T]](
	ctx context.Context,
	ws WorldState,
	objKey string,
) (out PT, err error) {
	// Read bytes directly when the transport can return the body in one response.
	bodies, err := LookupObjectBodies[T, PT](ctx, ws, []string{objKey})
	if err != nil {
		// A batch RPC may reject a valid block larger than its response
		// envelope.
		// Remote errors need not retain their Go type. The object read
		// remains authoritative.
		var state ObjectState
		out, state, err = LookupObject[T, PT](ctx, ws, objKey)
		ReleaseObjectState(state)
		return out, err
	}
	if !bodies[0].Exists {
		return out, ErrObjectNotFound
	}
	if ref := bodies[0].MissingRoot; ref != nil {
		return out, block.NotFoundError(ref)
	}
	return bodies[0].Body, nil
}

// LookupObjectBodyBytes looks up the transformed root body for an object.
// It returns nil, false, nil when the object does not exist, and
// block.NotFoundError when its root block is lost.
func LookupObjectBodyBytes(
	ctx context.Context,
	ws WorldState,
	objKey string,
) ([]byte, bool, error) {
	body, err := LookupObjectBodyEntry(ctx, ws, objKey)
	if err != nil {
		return nil, false, err
	}
	return body.Body, body.Exists, nil
}

// LookupObjectBodyEntry looks up the transformed root body of an object with
// its revision and, when the object state reports it, its ModSeqno. A missing
// object returns a body with Exists unset. An object whose root block is lost
// returns block.NotFoundError naming that block.
func LookupObjectBodyEntry(ctx context.Context, ws WorldState, objKey string) (*ObjectBody, error) {
	out, err := readObjectBodyEntry(ctx, ws, objKey)
	if err == nil {
		err = out.RootErr()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// readObjectBodyEntry reads one object's body entry through its own World
// storage cursor, reporting a lost root block as MissingRoot. The cursor is
// opened untracked: the object lookup through ws records the key, and the
// root block it fetches by ref is immutable, so a tracking view waits only on
// that object rather than on every commit.
func readObjectBodyEntry(ctx context.Context, ws WorldState, objKey string) (out *ObjectBody, err error) {
	err = Untracked(ws).AccessWorldState(ctx, nil, func(root *bucket_lookup.Cursor) error {
		out, err = lookupObjectBodyFrom(ctx, ws, root, objKey)
		return err
	})
	return out, err
}

// lookupObjectBodyFrom reads one object's body entry, fetching its root block
// through root, the World storage cursor the caller holds for the read. A
// root block that storage lacks sets MissingRoot instead of failing, so a
// batch can answer the other keys.
func lookupObjectBodyFrom(ctx context.Context, ws WorldState, root *bucket_lookup.Cursor, objKey string) (*ObjectBody, error) {
	return readObjectBodyFrom(ctx, ws, root, objKey, ObjectBodyVersion{}, 0, nil)
}

// readObjectBodyFrom reads one object's body entry. It skips the root block
// fetch when ws is read-only and the authorized object's (Rev, ModSeqno)
// matches a non-zero known version at or before pageSeqno. With a non-nil
// ctor it decodes the root block through the block cursor into
// ObjectBody.decoded instead of fetching its bytes.
func readObjectBodyFrom(
	ctx context.Context,
	ws WorldState,
	root *bucket_lookup.Cursor,
	objKey string,
	known ObjectBodyVersion,
	pageSeqno uint64,
	ctor func() block.Block,
) (*ObjectBody, error) {
	// Acquire the requested object state for the body read.
	out := &ObjectBody{ObjectKey: objKey}
	obj, found, err := ws.GetObject(ctx, objKey)
	if err != nil {
		ReleaseObjectState(obj)
		return nil, err
	}
	if !found {
		return out, nil
	}
	defer ReleaseObjectState(obj)

	// Read the object root, its revision, its ModSeqno, and its root hash.
	rootRef, rev, err := obj.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}
	out.Rev, out.Exists = rev, true
	out.rootHash = hashObjectRootRef(rootRef)
	out.ModSeqno, err = obj.GetModSeqno(ctx)
	if err != nil {
		return nil, err
	}

	// Skip the root block fetch only on a read-only snapshot when Rev and
	// ModSeqno are non-zero, match the caller's verified version at or before
	// pageSeqno, and the root ref, bucket, and transform hash matches.
	if known.Rev != 0 && known.ModSeqno != 0 &&
		ws.GetReadOnly() &&
		out.Rev == known.Rev && out.ModSeqno == known.ModSeqno &&
		out.ModSeqno <= pageSeqno &&
		(known.RootHash == 0 || out.rootHash == known.RootHash) {
		out.Unchanged = true
		return out, nil
	}

	// Follow the root only when it leaves the storage cursor's bucket or
	// transform. Otherwise read the root block in place.
	if !root.FollowsInPlace(rootRef) {
		followed, err := root.FollowRef(ctx, rootRef)
		if err != nil {
			return nil, err
		}
		defer followed.Release()
		root = followed
	}

	// Decode the root block for an in-process caller. The cursor answers from
	// the decoded-block cache, refreshes store state, and keeps the block with
	// its decoded refs. Its transaction is writable, so a cache hit is a
	// private copy unless the type is block.DecodedBlockShareable. An empty
	// root decodes as ctor's empty block; a lost one reports
	// block.ErrNotFound.
	_, bcs := root.BuildTransactionAtRef(nil, rootRef.GetRootRef())
	if ctor != nil {
		blk, err := bcs.Unmarshal(ctx, ctor)
		switch {
		case err == nil:
			out.decoded = blk
		case errors.Is(err, block.ErrNotFound):
			out.MissingRoot = rootRef.GetRootRef().Clone()
		default:
			return nil, err
		}
		return out, nil
	}

	// Fetch the root block. A store reports an absent root block either as
	// not found or as block.ErrNotFound; both mean the object's data is lost.
	body, keep, found, err := bcs.FetchWithKeep(ctx)
	if err != nil && !errors.Is(err, block.ErrNotFound) {
		return nil, err
	}
	switch {
	case found:
		out.Body, out.keep = body, keep
	case !rootRef.GetRootRef().GetEmpty():
		out.MissingRoot = rootRef.GetRootRef().Clone()
	}
	return out, nil
}

// hashObjectRootRef hashes the full serialized ObjectRef (bucket ID, root
// BlockRef, and transform config) so any bucket, ref, or transform change
// forces a fresh authorized fetch. Never returns zero for a valid ObjectRef.
func hashObjectRootRef(rootRef *bucket.ObjectRef) uint64 {
	// Marshal the full ObjectRef and hash its bytes.
	var h uint64
	if rootRef != nil {
		if raw, err := rootRef.MarshalVT(); err == nil {
			h = xxhash.Sum64(raw)
		}
	}

	// Map a zero digest to 1 so zero strictly means unset.
	if h == 0 {
		return 1
	}
	return h
}

// LookupObjectRef looks up & unmarshals an object ref from the world.
func LookupObjectRef[T any, PT block.Ptr[T]](
	ctx context.Context,
	access AccessWorldStateFunc,
	ref *bucket.ObjectRef,
) (out PT, err error) {
	_, err = AccessObject(ctx, access, ref, func(bcs *block.Cursor) error {
		out, err = block.UnmarshalBlock[T, PT](ctx, bcs)
		return err
	})
	return out, err
}

// CollectObjectBodies looks up and unmarshals the objects with the given keys.
//
// Returns two slices of length len(objKeys). If any objects are not found,
// their entries are nil and ErrObjectNotFound is returned with the rest.
// Returns nil, nil, err for any other error.
func CollectObjectBodies[T any, PT block.Ptr[T]](
	ctx context.Context,
	ws WorldState,
	objKeys []string,
) ([]PT, []ObjectState, error) {
	// Collect object bodies and states, releasing acquired states on failure.
	objs := make([]PT, len(objKeys))
	objStates := make([]ObjectState, len(objKeys))
	var retErr error
	for i, objKey := range objKeys {
		obj, objState, err := LookupObject[T, PT](ctx, ws, objKey)
		if err != nil {
			ReleaseObjectState(objState)
			if err == ErrObjectNotFound {
				retErr = err
				continue
			}
			for _, objState := range objStates {
				ReleaseObjectState(objState)
			}
			return nil, nil, err
		}
		objs[i] = obj
		objStates[i] = objState
	}

	return objs, objStates, retErr
}
