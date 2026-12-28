package packcopy_world

import (
	"context"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	"github.com/sirupsen/logrus"
)

const (
	// WalkConcurrency is the number of reads a walk keeps in flight when
	// its config specifies none.
	WalkConcurrency = 64
	// WalkConcurrencyMax bounds the reads a walk keeps in flight.
	WalkConcurrencyMax = 1024
	// walkRetries is the number of rounds a walk tries its failed reads
	// again.
	walkRetries = 3
	// walkRetryWait is the wait before the first retry round. Each later
	// round waits longer.
	walkRetryWait = 5 * time.Second
	// walkFirstHoles is the number of holes a walk's status lists.
	walkFirstHoles = 20
	// walkAdmitEvery is the number of reads a walk worker does between
	// waits on the walk's gate.
	walkAdmitEvery = 64
	// walkReadTimeout bounds one read when the config specifies no bound.
	walkReadTimeout = 20 * time.Second
	// walkPersistEvery is how often a walk saves its position when the
	// config specifies no interval.
	walkPersistEvery = 30 * time.Second
	// walkPersistShare bounds the share of the walk's time spent saving its
	// position: after a save that took d, the next waits at least d times
	// walkPersistShare.
	walkPersistShare = 20
)

// Reasons a walk records a hole.
const (
	// HoleMissing is a block no source holds.
	HoleMissing = "missing"
	// HoleError is a block whose reads failed on every try.
	HoleError = "error"
	// HoleUntyped is a block read without its refs and of no known type.
	HoleUntyped = "untyped"
	// HoleUndecodable is a block read without its refs whose type did not
	// decode it.
	HoleUndecodable = "undecodable"
)

// Visited marks of a walk.
const (
	// walkSeen is a block queued or read.
	walkSeen uint8 = 1
	// walkUntyped is a block read without its refs and with no type, which a
	// later typed reach reads again.
	walkUntyped uint8 = 2
)

// Walk stages, the index of a stage's stack.
const (
	// walkStageWorld is the stage for the World's trees and their okra
	// pages.
	walkStageWorld = 0
	// walkStageObjects is the stage for the Objects, their roots and
	// their bodies.
	walkStageObjects = 1
)

// WalkSource is what a walk reads blocks from.
type WalkSource interface {
	// GetStoredBlock reads a block and the refs its store knows.
	GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error)
}

// DecodedStore stores a block read without its refs with the refs its type
// decodes, as provider_local.BlockStore does.
type DecodedStore interface {
	// StoreDecodedRefs stores data as ref's block with edges as its refs,
	// held-only ones included, since the store marks its list as proved.
	StoreDecodedRefs(ctx context.Context, ref *block.BlockRef, data []byte, edges block.Edges) error
}

// WalkHole is a block a walk could not read or learn the refs of.
type WalkHole struct {
	// Ref is the block.
	Ref *block.BlockRef
	// Parent is the block that referenced this block, nil for a pinned
	// root.
	Parent *block.BlockRef
	// Reason is one of the Hole constants.
	Reason string
	// Detail is the error behind the hole, empty for none.
	Detail string
}

// walkItem is one block a walk will read.
type walkItem struct {
	// ref is the block.
	ref *block.BlockRef
	// parent is the block that referenced this block, nil for a pinned
	// root.
	parent *walkNode
	// typ is the block's type, nil when unknown.
	typ any
	// stage is the stage the block belongs to.
	stage uint8
	// okraValue marks the value of an entry of an okra page or a page tree
	// page.
	okraValue bool
}

// walkNode is a block the walk read, kept while a block it referenced waits,
// so a saved position records each waiting block's parent. A node whose type
// a save cannot record keeps its own parent, so a resume can type the node
// from its path. A node does not change once built.
type walkNode struct {
	// ref is the block.
	ref *block.BlockRef
	// parent is the block that referenced this block, nil for a pinned root
	// or a node whose type a save records.
	parent *walkNode
	// typ is the block's type, nil when unknown.
	typ any
	// stage is the stage the block was read in.
	stage uint8
}

// walkKey is a block's key in a walk's visited set.
type walkKey [32]byte

// keyOf returns ref's key: its digest, or a digest of the marshaled hash for a
// hash of another size.
func keyOf(ref *block.BlockRef) walkKey {
	// A digest of the key's size is the key.
	var k walkKey
	h := ref.GetHash().GetHash()
	if len(h) == len(k) {
		copy(k[:], h)
		return k
	}

	// Any other hash is digested.
	data, _ := ref.GetHash().MarshalVT()
	return sha256.Sum256(data)
}

// walkSample is a read count at a time.
type walkSample struct {
	// at is when the count was taken.
	at time.Time
	// reads is the count.
	reads uint64
}

// NewWalk builds a walk of the World pin records, from its roots.
func NewWalk(le *logrus.Entry, conf WalkConfig, pin *WalkPin) (*Walk, error) {
	if len(pin.GetHeads()) == 0 || pin.GetHeads()[0].GetRootRef().GetEmpty() {
		return nil, errors.New("the walk's pin names no World root")
	}
	state := &WalkState{
		Pin:         pin.CloneVT(),
		Phase:       WalkPhase_WALK_PHASE_WORLD,
		Concurrency: uint32(walkConc(conf.Concurrency, 0)), //nolint:gosec // bounded by WalkConcurrencyMax.
		StartedAt:   time.Now().UnixMilli(),
	}
	return newWalk(le, conf, state, &WalkStatus{}, false), nil
}

// ResumeWalk builds a walk that continues the position conf.StatePath holds.
// It reads the file's header. Run reads the rest. A walk the file records as
// done is refused.
func ResumeWalk(le *logrus.Entry, conf WalkConfig) (*Walk, error) {
	// Read the saved header, refusing a done walk.
	state, err := ReadWalkState(conf.StatePath)
	if err != nil {
		return nil, err
	}
	if state.GetPhase() == WalkPhase_WALK_PHASE_DONE {
		return nil, errors.New("the saved walk is done")
	}

	// Continue its counts as one more run, at the saved concurrency unless
	// the config specifies one.
	status := state.GetStatus().CloneVT()
	if status == nil {
		status = &WalkStatus{}
	}
	state.Status = nil
	state.Resumes++
	state.Concurrency = uint32(walkConc(conf.Concurrency, int(state.GetConcurrency()))) //nolint:gosec // bounded by WalkConcurrencyMax.
	return newWalk(le, conf, state, status, true), nil
}

// walkConc returns the reads a walk keeps in flight: conc, else saved, else
// WalkConcurrency, at most WalkConcurrencyMax.
func walkConc(conc, saved int) int {
	switch {
	case conc > 0:
	case saved > 0:
		conc = saved
	default:
		conc = WalkConcurrency
	}
	return min(conc, WalkConcurrencyMax)
}

// newWalk builds a walk from its saved header and counts.
func newWalk(le *logrus.Entry, conf WalkConfig, state *WalkState, status *WalkStatus, resume bool) *Walk {
	// Build the walk at the saved concurrency.
	w := &Walk{
		le:      le,
		conf:    conf,
		conc:    int(state.GetConcurrency()),
		resume:  resume,
		reg:     walkRegistry(conf.RootTypes),
		state:   state,
		flying:  make(map[uint64]walkItem),
		visited: make(map[walkKey]uint8),
		status:  status,
	}
	w.cond = sync.NewCond(&w.mtx)
	if w.conc <= 0 {
		w.conc = WalkConcurrency
	}

	// Show the pin in the status.
	w.status.Concurrency = uint32(w.conc) //nolint:gosec // bounded by WalkConcurrencyMax.
	w.status.Head = state.GetPin().GetHeads()[0].GetRootRef().MarshalString()
	w.status.Seqno = state.GetPin().GetSeqno()
	w.status.Resumes = state.GetResumes()
	if w.status.Stage == "" || w.status.Stage == "done" {
		w.status.Stage = "world"
	}

	// Fill in the bounds the config leaves unset.
	if conf.ReadTimeout <= 0 {
		w.conf.ReadTimeout = walkReadTimeout
	}
	if conf.PersistEvery <= 0 {
		w.conf.PersistEvery = walkPersistEvery
	}
	return w
}

// treePageKind reports whether kind is a page of an okra tree or of a page
// tree, the two trees whose pages hold entry values.
func treePageKind(kind string) bool {
	return kind == KindOkraPage || kind == KindPageTreePage
}

// mergeStoredRefs adds the refs a store knows that the typed refs lack.
func mergeStoredRefs(typed []packcopy.TypedRef, refs []*block.BlockRef) []packcopy.TypedRef {
	// With no typed refs, the stored refs are the children, untyped.
	if len(typed) == 0 {
		out := make([]packcopy.TypedRef, 0, len(refs))
		for _, r := range refs {
			out = append(out, packcopy.TypedRef{Ref: r})
		}
		return out
	}

	// Add each stored ref the typed refs lack.
	seen := make(map[walkKey]struct{}, len(typed))
	for _, t := range typed {
		if !t.Ref.GetEmpty() {
			seen[keyOf(t.Ref)] = struct{}{}
		}
	}
	for _, r := range refs {
		if r.GetEmpty() {
			continue
		}
		if _, ok := seen[keyOf(r)]; !ok {
			typed = append(typed, packcopy.TypedRef{Ref: r})
		}
	}
	return typed
}

// WalkFields returns the log fields of a walk's progress.
func WalkFields(st *WalkStatus) logrus.Fields {
	return logrus.Fields{
		"stage":        st.GetStage(),
		"reads":        st.GetReads(),
		"bytes":        st.GetBytes(),
		"okra-roots":   st.GetOkraRoots(),
		"okra-pages":   st.GetOkraPages(),
		"okra-values":  st.GetOkraValues(),
		"objects":      st.GetObjects(),
		"refs-unknown": st.GetRefsUnknown(),
		// known-refs is the blocks read with their refs, or kept with the
		// refs their type decoded.
		"known-refs":    st.GetReads() - st.GetRefsUnknown() + st.GetKeptDecoded(),
		"kept-decoded":  st.GetKeptDecoded(),
		"keep-failed":   st.GetKeepFailed(),
		"keep-held":     st.GetKeepHeld(),
		"keep-deferred": st.GetKeepDeferred(),
		"missing":       st.GetMissing(),
		"errors":        st.GetErrors(),
		"retried":       st.GetRetried(),
		"untyped":       st.GetUntyped(),
		"undecodable":   st.GetUndecodable(),
		"resumes":       st.GetResumes(),
		"frontier":      st.GetFrontier(),
	}
}
