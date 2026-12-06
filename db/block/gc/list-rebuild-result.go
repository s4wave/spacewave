package block_gc

import "github.com/s4wave/spacewave/db/block"

// ListRebuildResult is what a list rebuild verified and wrote.
type ListRebuildResult struct {
	// Verified counts the lists checked against their block's decoded refs.
	Verified uint64
	// Rewritten counts those written because they were missing or lacked
	// children the decoded refs reference.
	Rewritten uint64
	// Dropped counts the blocks whose decoded refs lack a child their
	// unverified stored list references. A stored list can only miss
	// children, so every edge it holds is real, and such a report means a
	// wrong constructor or a decoder bug: the rebuild keeps the stored list
	// and leaves the block on the front.
	Dropped uint64
	// DroppedSample lists up to sampleSize of them.
	DroppedSample []*block.BlockRef
	// Front counts the blocks on the settle's front when Finish returned:
	// unverified blocks a holder reaches that no Verify wrote, or on a dry
	// run the front before any rebuild. Any keeps the old generation Open,
	// so the collector frees nothing it holds.
	Front uint64
	// FrontSample lists up to sampleSize of them.
	FrontSample []*block.BlockRef

	// MarkedRead counts the marked lists the rebuild compared with their
	// block's decoded refs.
	MarkedRead uint64
	// MarkedMatched counts those that reference every child the content
	// references.
	MarkedMatched uint64
	// MarkedLacking counts the lists the sweep would trust despite lacking
	// a child the content references, so the sweep would free a child the
	// block still references.
	MarkedLacking uint64
	// MarkedLackingSample lists up to sampleSize of them, each with the
	// first child it lacks.
	MarkedLackingSample []MarkedListSample
	// MarkedRefused counts the lacking marked lists that also reference a
	// child the decoded refs lack. A wrong decoder or a second type of the
	// block explains that disagreement. The rebuild writes their union too,
	// since leaving a marked list lacking lets the sweep free the child.
	MarkedRefused uint64
	// MarkedUndecodable counts the visits to a block with a marked list
	// that the walker could not decode, or not with certainty, so that
	// visit compared nothing and the list kept its mark. It is an upper bound on the lists left
	// uncompared: a block the walk also reaches under a type that decodes,
	// as a World root that an operation's payload references, is counted
	// here and compared there.
	MarkedUndecodable uint64
	// MarkedUndecodableSample lists up to sampleSize of them.
	MarkedUndecodableSample []MarkedListSample
}

// samples returns an empty result carrying res's samples, which a batch
// extends.
func (res *ListRebuildResult) samples() ListRebuildResult {
	return ListRebuildResult{
		DroppedSample:           res.DroppedSample,
		MarkedLackingSample:     res.MarkedLackingSample,
		MarkedUndecodableSample: res.MarkedUndecodableSample,
	}
}

// add adds a batch's counts and takes its samples, which extend res's.
func (res *ListRebuildResult) add(b ListRebuildResult) {
	// Add what the batch wrote.
	res.Verified += b.Verified
	res.Rewritten += b.Rewritten
	res.Dropped += b.Dropped
	res.DroppedSample = b.DroppedSample

	// Add what the batch found comparing the marked lists.
	res.MarkedRead += b.MarkedRead
	res.MarkedMatched += b.MarkedMatched
	res.MarkedLacking += b.MarkedLacking
	res.MarkedLackingSample = b.MarkedLackingSample
	res.MarkedRefused += b.MarkedRefused
	res.MarkedUndecodable += b.MarkedUndecodable
	res.MarkedUndecodableSample = b.MarkedUndecodableSample
}

// compareMarked counts p's marked list value against p's decoded refs and
// reports whether the list lacks a child they reference.
func (res *ListRebuildResult) compareMarked(p pendingList, value []byte) (bool, error) {
	// Count an undecodable block's marked list.
	if p.undecodable {
		res.MarkedUndecodable++
		if len(res.MarkedUndecodableSample) < sampleSize {
			res.MarkedUndecodableSample = append(res.MarkedUndecodableSample, MarkedListSample{Ref: p.entry.Ref, Type: p.typ})
		}
		return false, nil
	}

	// Find the first child the content references that the list lacks.
	res.MarkedRead++
	old, encoded := listKeys(value), EncodeChildren(p.entry.Refs)
	union, err := unionChildren(old, encoded)
	if err != nil {
		return false, err
	}
	gained, err := appendGained(nil, old, union)
	if err != nil {
		return false, err
	}
	if len(gained) == 0 {
		res.MarkedMatched++
		return false, nil
	}

	// Count and sample the lacking list, and a disagreement with it.
	res.MarkedLacking++
	if !containsChildren(encoded, old) {
		res.MarkedRefused++
	}
	if len(res.MarkedLackingSample) < sampleSize {
		missing, _, err := ParseBlockKey(gained[0])
		if err != nil {
			return false, err
		}
		res.MarkedLackingSample = append(res.MarkedLackingSample, MarkedListSample{Ref: p.entry.Ref, Type: p.typ, Missing: missing})
	}
	return true, nil
}
