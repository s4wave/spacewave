package sobject_sync

import (
	"bytes"
	"crypto/sha256"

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

// omitHeld returns records, whose record hashes are hashes, without those the
// offer references, and the runs that put them back.
func omitHeld[T any](records []T, hashes, offer [][]byte) ([]T, []*SOSyncHeldRun) {
	// A receiver that holds nothing receives every record.
	if len(offer) == 0 {
		return records, nil
	}
	positions := make(map[sobject_stateindex.Hash]uint32, len(offer))
	for i, hash := range offer {
		if len(hash) == sha256.Size {
			positions[sobject_stateindex.Hash(hash)] = uint32(i)
		}
	}

	// Keep each record the receiver lacks, and extend or start a run for each
	// record the receiver holds.
	var kept []T
	var runs []*SOSyncHeldRun
	for i, record := range records {
		offered, ok := positions[sobject_stateindex.Hash(hashes[i])]
		if !ok {
			kept = append(kept, record)
			continue
		}
		index := uint32(i)
		if n := len(runs); n != 0 {
			last := runs[n-1]
			if last.Index+last.Count == index && last.Offer+last.Count == offered {
				last.Count++
				continue
			}
		}
		runs = append(runs, &SOSyncHeldRun{Index: index, Offer: offered, Count: 1})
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

	// Fill the gap before each run from the delivered records, then the run
	// from the held list.
	var out []T
	for _, run := range runs {
		index, offer, count := int(run.GetIndex()), int(run.GetOffer()), int(run.GetCount())
		gap := index - len(out)
		if count == 0 || gap < 0 || gap > len(delivered) || offer+count > len(held) {
			return nil, errHeldRecord
		}
		out = append(out, delivered[:gap]...)
		delivered = delivered[gap:]
		out = append(out, held[offer:offer+count]...)
	}
	return append(out, delivered...), nil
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
	state.ControlMessages, restore.ControlMessages = omitHeld(state.ControlMessages, index.RecordHashes(sobject_stateindex.ListControlMessages), held.GetControlMessages())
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
	if state.KeyEpochs, err = restoreHeld(state.KeyEpochs, restore.GetKeyEpochs(), held.GetKeyEpochs()); err != nil {
		return err
	}
	for i, epoch := range state.KeyEpochs {
		state.KeyEpochs[i] = epoch.CloneVT()
	}
	if state.Ops, err = restoreHeld(state.Ops, restore.GetOps(), held.GetOps()); err != nil {
		return err
	}
	if state.Sequence, err = restoreHeld(state.Sequence, restore.GetSequence(), held.GetSequence()); err != nil {
		return err
	}
	state.ControlMessages, err = restoreHeld(state.ControlMessages, restore.GetControlMessages(), held.GetControlMessages())
	return err
}
