package provider_local

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/sobject"
)

// TestValidateTransitionBoundsAcceptsLargeState checks that a delivered shared
// object larger than one checkpoint is accepted while it is within one sync
// frame of state, and that one over the bound or with too much history is not.
func TestValidateTransitionBoundsAcceptsLargeState(t *testing.T) {
	// Deliver a state of 4 MiB of operations, over MaxCheckpointBytes and
	// within one sync frame.
	object := &pairing.SharedObject{State: &sobject.SOState{}}
	for range 4 {
		object.State.Ops = append(object.State.Ops, &sobject.SOOperation{Inner: make([]byte, sobject.MaxInnerDataSize)})
	}
	if object.SizeVT() <= sobject.MaxCheckpointBytes || object.SizeVT() > sobject.MaxSyncStateSize {
		t.Fatalf("object is %d bytes, want between %d and %d", object.SizeVT(), sobject.MaxCheckpointBytes, sobject.MaxSyncStateSize)
	}
	if err := validateTransitionBounds(object); err != nil {
		t.Fatalf("a state within one frame: %v", err)
	}

	// A state and lineage over the bound are refused.
	over := &pairing.SharedObject{State: &sobject.SOState{}}
	for range maxTransitionBytes/sobject.MaxInnerDataSize + 1 {
		over.State.Ops = append(over.State.Ops, &sobject.SOOperation{Inner: make([]byte, sobject.MaxInnerDataSize)})
	}
	if err := validateTransitionBounds(over); !errors.Is(err, sobject.ErrConfigHistoryUnavailable) {
		t.Fatalf("a state over the bound: %v", err)
	}
	history := &pairing.SharedObject{}
	for range sobject.MaxConfigSuffixEntries + 1 {
		history.ConfigLineage = append(history.ConfigLineage, &sobject.SOConfigChange{})
	}
	if err := validateTransitionBounds(history); !errors.Is(err, sobject.ErrConfigHistoryUnavailable) {
		t.Fatalf("a lineage over the entry bound: %v", err)
	}
}
