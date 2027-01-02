package sobject_sync

import (
	"bytes"
	"crypto/sha256"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_stateindex "github.com/s4wave/spacewave/core/sobject/stateindex"
)

// A catch-up sends only the records the receiver lacks. The receiver's
// history request references each record of the state it holds, its config,
// checkpoint, key epochs, operations, positions and control messages, by
// record hash. The sender omits each record the receiver referenced and says
// where the record goes back. The receiver puts its own copy there and checks
// the rebuilt state against the advertised digest. A peer k operations behind
// receives the k operations, a few runs and the state's small fields. A
// receiver that holds nothing receives every record, so a full snapshot takes
// the same path.
//
// The record hashes come from the index of each state, which every stream of
// the object shares. A record hash is SHA-256 of the record's encoding, not its
// Hash: Hash covers only Inner, so two copies of one operation with different
// signatures share it, and putting back the wrong copy would fail the digest.

// errHeldRecord is returned when a snapshot puts back a record the receiver
// did not offer, or places one at an impossible index.
var errHeldRecord = errors.New("snapshot restores an unknown or misplaced held record")

// offerHeld references the records index names, those of the receiver's pinned
// state, in a history request. When the record hashes would not fit in one
// frame, the request references none, and the sender sends every record.
func offerHeld(index *sobject_stateindex.Index, request *SOSyncHistoryRequest) {
	// Reference the singular records and each list.
	descriptor := index.Descriptor()
	request.Held = &SOSyncHeld{
		Config:          descriptor.GetConfigRecord(),
		Checkpoint:      descriptor.GetCheckpointRecord(),
		KeyEpochs:       index.RecordHashes(sobject_stateindex.ListKeyEpochs),
		Ops:             index.RecordHashes(sobject_stateindex.ListOps),
		Sequence:        index.RecordHashes(sobject_stateindex.ListSequence),
		ControlMessages: index.RecordHashes(sobject_stateindex.ListControlMessages),
	}

	// Offer nothing when the record hashes exceed the frame budget.
	if (&SOSyncMessage{Body: &SOSyncMessage_HistoryRequest{HistoryRequest: request}}).SizeVT() > maxMessageSize {
		request.Held = nil
	}
}

// omitHeldLinearCutoff is the maximum number of middle records checked by
// linear scan before building a hash map over offer.
const omitHeldLinearCutoff = 8

// appendHeldRun appends or coalesces a contiguous run onto runs.
func appendHeldRun(runs []*SOSyncHeldRun, index, offer, count uint32) []*SOSyncHeldRun {
	// Coalesce with the previous run when both record and offer indices continue.
	if n := len(runs); n != 0 {
		last := runs[n-1]
		if last.Index+last.Count == index && last.Offer+last.Count == offer {
			last.Count += count
			return runs
		}
	}
	return append(runs, &SOSyncHeldRun{Index: index, Offer: offer, Count: count})
}

// omitHeld returns records, whose record hashes are hashes, without those the
// offer references, and the runs that put them back.
func omitHeld[T any](records []T, hashes, offer [][]byte) ([]T, []*SOSyncHeldRun) {
	// A receiver that holds nothing receives every record.
	if len(offer) == 0 || len(records) == 0 {
		return records, nil
	}

	// Match common prefix and suffix runs directly without allocating a map.
	prefix := 0
	for prefix < len(records) && prefix < len(offer) &&
		len(offer[prefix]) == sha256.Size && bytes.Equal(hashes[prefix], offer[prefix]) {
		prefix++
	}
	suffix := 0
	for suffix < len(records)-prefix && suffix < len(offer)-prefix {
		ri := len(records) - 1 - suffix
		oi := len(offer) - 1 - suffix
		if len(offer[oi]) != sha256.Size || !bytes.Equal(hashes[ri], offer[oi]) {
			break
		}
		suffix++
	}

	// Emit the prefix run when any leading records matched.
	var kept []T
	var runs []*SOSyncHeldRun
	if prefix > 0 {
		runs = appendHeldRun(runs, 0, 0, uint32(prefix)) //nolint:gosec
	}

	// Match the remaining middle slice with a linear scan when small, or a hash
	// map when many records differ.
	midEnd := len(records) - suffix
	midCount := midEnd - prefix
	if midCount > 0 && midCount <= omitHeldLinearCutoff {
		for i := prefix; i < midEnd; i++ {
			target := hashes[i]
			found := -1
			for j, o := range slices.Backward(offer) {
				if len(o) == sha256.Size && bytes.Equal(o, target) {
					found = j
					break
				}
			}
			if found < 0 {
				kept = append(kept, records[i])
				continue
			}
			runs = appendHeldRun(runs, uint32(i), uint32(found), 1) //nolint:gosec
		}
	} else if midCount > omitHeldLinearCutoff {
		positions := make(map[sobject_stateindex.Hash]uint32, len(offer))
		for i, hash := range offer {
			if len(hash) == sha256.Size {
				positions[sobject_stateindex.Hash(hash)] = uint32(i) //nolint:gosec
			}
		}
		for i := prefix; i < midEnd; i++ {
			offered, ok := positions[sobject_stateindex.Hash(hashes[i])]
			if !ok {
				kept = append(kept, records[i])
				continue
			}
			runs = appendHeldRun(runs, uint32(i), offered, 1) //nolint:gosec
		}
	}

	// Emit the suffix run when any trailing records matched.
	if suffix > 0 {
		runs = appendHeldRun(runs, uint32(midEnd), uint32(len(offer)-suffix), uint32(suffix)) //nolint:gosec
	}
	return kept, runs
}

// restoreHeld rebuilds a list from the delivered records and the runs, which
// place records of held, the receiver's pinned list, in increasing index
// order. Every delivered record and every placed record lands at exactly one
// index.
func restoreHeld[T any](delivered []T, runs []*SOSyncHeldRun, held []T) ([]T, error) {
	// A snapshot that omits nothing is complete.
	if len(runs) == 0 {
		return delivered, nil
	}

	// Pre-size the output slice to avoid repeated growth on large lists,
	// capping pre-allocation to a single copy of delivered plus held.
	total := len(delivered)
	capBound := len(delivered) + len(held)
	for _, run := range runs {
		count := int(run.GetCount())
		if count >= capBound-total {
			total = capBound
			break
		}
		total += max(count, 0)
	}

	// Fill the gap before each run from the delivered records, then the run
	// from the held list. A 32-bit int turns a large field negative.
	out := make([]T, 0, total)
	for _, run := range runs {
		index, offer, count := int(run.GetIndex()), int(run.GetOffer()), int(run.GetCount())
		gap := index - len(out)
		if count <= 0 || gap < 0 || gap > len(delivered) || offer < 0 || offer > len(held) || count > len(held)-offer {
			return nil, errHeldRecord
		}
		out = append(out, delivered[:gap]...)
		delivered = delivered[gap:]
		out = append(out, held[offer:offer+count]...)
	}
	return append(out, delivered...), nil
}

// restoreRecords is restoreHeld for a list of state records. A snapshot may
// place one held record at several indexes, so it refuses runs whose records
// encode past maxMessageSize, which bounds a whole state. Otherwise a small
// snapshot that repeats a run would rebuild a list of any size.
func restoreRecords[T interface{ SizeVT() int }](delivered []T, runs []*SOSyncHeldRun, held []T) ([]T, error) {
	// Add up the placed records, stopping at the bound. A 32-bit int turns a
	// large field negative.
	size := 0
	for _, run := range runs {
		offer, count := int(run.GetOffer()), int(run.GetCount())
		if offer < 0 || count < 0 || offer > len(held) || count > len(held)-offer {
			return nil, errHeldRecord
		}
		for _, record := range held[offer : offer+count] {
			size += record.SizeVT()
			if size > maxMessageSize {
				return nil, errHeldRecord
			}
		}
	}

	// Place them.
	return restoreHeld(delivered, runs, held)
}

// omitRequestHeld removes the records held references from state, a shallow
// copy of the state index names, and returns where they go back.
func omitRequestHeld(state *sobject.SOState, index *sobject_stateindex.Index, held *SOSyncHeld) *SOSyncRestore {
	// Omit the singular records the receiver holds byte for byte.
	restore, descriptor := &SOSyncRestore{}, index.Descriptor()
	if hash := held.GetConfig(); len(hash) != 0 && bytes.Equal(hash, descriptor.GetConfigRecord()) {
		restore.Config, state.Config = true, nil
	}
	if hash := held.GetCheckpoint(); len(hash) != 0 && bytes.Equal(hash, descriptor.GetCheckpointRecord()) {
		restore.Checkpoint, state.Checkpoint = true, nil
	}

	// Omit from each list in turn.
	state.KeyEpochs, restore.KeyEpochs = omitHeld(state.KeyEpochs, index.RecordHashes(sobject_stateindex.ListKeyEpochs), held.GetKeyEpochs())
	state.Ops, restore.Ops = omitHeld(state.Ops, index.RecordHashes(sobject_stateindex.ListOps), held.GetOps())
	state.Sequence, restore.Sequence = omitHeld(state.Sequence, index.RecordHashes(sobject_stateindex.ListSequence), held.GetSequence())
	state.ControlMessages, restore.ControlMessages = omitHeld(
		state.ControlMessages,
		index.RecordHashes(sobject_stateindex.ListControlMessages),
		held.GetControlMessages(),
	)
	return restore
}

// restoreRequestHeld puts the records snapshot omits back into state from
// held, the state the request offered, or nil when the request offered nothing.
func restoreRequestHeld(state *sobject.SOState, held *sobject.SOState, snapshot *SOSyncSnapshot) error {
	// Put back the singular records, which the snapshot must not also carry,
	// as copies the state owns.
	restore := snapshot.GetRestore()
	if restore == nil {
		return nil
	}
	if restore.GetConfig() {
		if state.Config.SizeVT() != 0 || held.GetConfig().SizeVT() == 0 {
			return errHeldRecord
		}
		state.Config = held.GetConfig().CloneVT()
	}
	if restore.GetCheckpoint() {
		if state.Checkpoint.SizeVT() != 0 || held.GetCheckpoint().SizeVT() == 0 {
			return errHeldRecord
		}
		state.Checkpoint = held.GetCheckpoint().CloneVT()
	}

	// Restore each list in turn. A state owns its config, checkpoint and key
	// epochs, as Clone copies them, and shares its signed records.
	var err error
	if state.KeyEpochs, err = restoreRecords(state.KeyEpochs, restore.GetKeyEpochs(), held.GetKeyEpochs()); err != nil {
		return err
	}
	for i, epoch := range state.KeyEpochs {
		state.KeyEpochs[i] = epoch.CloneVT()
	}
	if state.Ops, err = restoreRecords(state.Ops, restore.GetOps(), held.GetOps()); err != nil {
		return err
	}
	if state.Sequence, err = restoreRecords(state.Sequence, restore.GetSequence(), held.GetSequence()); err != nil {
		return err
	}
	state.ControlMessages, err = restoreRecords(state.ControlMessages, restore.GetControlMessages(), held.GetControlMessages())
	return err
}
