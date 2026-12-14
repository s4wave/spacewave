package world

import (
	"context"
	"slices"
)

// SortDeleteObjectKeys returns the distinct keys in ascending order, the
// order DeleteObjects removes them in.
func SortDeleteObjectKeys(keys []string) []string {
	// Sort a private copy so the caller's batch keeps its order.
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

// DeleteObjectsResult maps the set of removed keys onto the DeleteObjects
// input: true at the first occurrence of each removed key, false elsewhere.
func DeleteObjectsResult(keys []string, removed map[string]struct{}) []bool {
	// Mark the first occurrence of each removed key.
	deleted := make([]bool, len(keys))
	marked := make(map[string]struct{}, len(removed))
	for i, key := range keys {
		if _, ok := removed[key]; !ok {
			continue
		}
		if _, dup := marked[key]; dup {
			continue
		}
		marked[key] = struct{}{}
		deleted[i] = true
	}
	return deleted
}

// DeletedObjectKeys returns the keys a DeleteObjects result marks removed,
// in the ascending order DeleteObjects removed them.
func DeletedObjectKeys(keys []string, deleted []bool) []string {
	// Collect the marked keys, then order them as the batch applied them.
	var out []string
	for i, key := range keys {
		if i < len(deleted) && deleted[i] {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// DeleteObjectsEach implements DeleteObjects with one DeleteObject per
// distinct key in ascending order, for a WorldState without a batch path.
func DeleteObjectsEach(ctx context.Context, ws WorldStateObject, keys []string) ([]bool, error) {
	// Delete each distinct key in order, recording the keys that existed.
	removed := make(map[string]struct{}, len(keys))
	for _, key := range SortDeleteObjectKeys(keys) {
		found, err := ws.DeleteObject(ctx, key)
		if err != nil {
			return nil, err
		}
		if found {
			removed[key] = struct{}{}
		}
	}

	// Report one flag per input key.
	return DeleteObjectsResult(keys, removed), nil
}
