package forge_lib_kvtx

import "testing"

// TestOpValidateInheritsInput checks nested operations inherit every form of
// their parent's value, as the queue applies it, and still need one.
func TestOpValidateInheritsInput(t *testing.T) {
	// Accept a nested SET under each form of value.
	nested := []*Op{{Key: "nested", OpType: OpType_OpType_SET}}
	for name, op := range map[string]*Op{
		"value_string": {Key: "a", OpType: OpType_OpType_SET, ValueString: "value", Ops: nested},
		"value_input":  {Key: "a", OpType: OpType_OpType_SET, ValueInput: "input", Ops: nested},
	} {
		if err := op.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Refuse one with no value to inherit.
	op := &Op{Key: "a", OpType: OpType_OpType_CHECK_EXISTS, Ops: nested}
	if err := op.Validate(); err == nil {
		t.Error("accepted a SET without a value")
	}
}
