package target_json

import (
	"testing"

	"github.com/aperturerobotics/fastjson"
)

// TestTargetMapMarshalKeepsEachTarget marshals a map of three different targets
// and requires each key to keep its own target.
func TestTargetMapMarshalKeepsEachTarget(t *testing.T) {
	// Give each target its own input and controller.
	targets := &TargetMap{}
	want := map[string]string{"a": "input-a", "b": "input-b", "c": "input-c"}
	if err := targets.UnmarshalJSON([]byte(`{
		"a": {"inputs": [{"name": "input-a"}], "exec": {"controller": {"id": "input-a", "rev": 1}}},
		"b": {"inputs": [{"name": "input-b"}], "exec": {"controller": {"id": "input-b", "rev": 2}}},
		"c": {"inputs": [{"name": "input-c"}], "exec": {"controller": {"id": "input-c", "rev": 3}}}
	}`)); err != nil {
		t.Fatal(err)
	}

	// Read back what was written, both directly and through another map.
	data, err := targets.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	again := &TargetMap{}
	if err := again.UnmarshalJSON(data); err != nil {
		t.Fatal(err)
	}
	if len(again.underlying) != len(want) {
		t.Fatalf("read %d targets from %s, want %d", len(again.underlying), data, len(want))
	}
	parsed, err := fastjson.ParseBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	for key, name := range want {
		input := string(parsed.GetStringBytes(key, "inputs", "0", "name"))
		controller := string(parsed.GetStringBytes(key, "exec", "controller", "id"))
		if input != name || controller != name {
			t.Errorf("target %s has input %q and controller %q, want %q in %s", key, input, controller, name, data)
		}
	}
}
