package space_test

import (
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
)

// TestSharedObjectRefFromEngineId verifies that a Space engine ID round-trips
// to the SharedObjectRef it was built from and that other IDs are refused.
func TestSharedObjectRefFromEngineId(t *testing.T) {
	// Round-trip a Space ref through its world engine ID.
	const soID = "01m53bk6w4stp0d9mb0rp6kd7x"
	want := sobject.NewSharedObjectRef("local", "acct", soID, soID)
	got, ok := space.SharedObjectRefFromEngineId(space.SpaceEngineId(want))
	if !ok || !got.EqualVT(want) {
		t.Fatalf("round trip = %v %v, want %v", got, ok, want)
	}

	// Refuse IDs of another body type or with missing or extra segments.
	for _, engineID := range []string{
		"",
		"world/local/acct/" + soID,
		"space/local/acct",
		"space/local//" + soID,
		"space/local/acct/" + soID + "/extra",
	} {
		if ref, ok := space.SharedObjectRefFromEngineId(engineID); ok {
			t.Errorf("SharedObjectRefFromEngineId(%q) = %v, want refused", engineID, ref)
		}
	}
}
