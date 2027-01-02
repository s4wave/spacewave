package refwalk

import (
	"reflect"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
)

// TestProtobufFieldNumberBounds verifies that protobufFieldNumber accepts
// valid protobuf field numbers and rejects zero, negative, non-numeric, and
// out-of-range values that would overflow protowire.Number (int32) or exceed
// protowire.MaxValidNumber.
func TestProtobufFieldNumberBounds(t *testing.T) {
	// Check valid boundary field numbers from MinValidNumber to MaxValidNumber.
	validCases := []struct {
		name string
		tag  reflect.StructTag
		want protowire.Number
	}{
		{name: "min", tag: `protobuf:"bytes,1,opt,name=a"`, want: protowire.MinValidNumber},
		{name: "ordinary", tag: `protobuf:"bytes,2,opt,name=tx"`, want: 2},
		{name: "max", tag: `protobuf:"varint,536870911,opt,name=max"`, want: protowire.MaxValidNumber},
	}
	for _, tc := range validCases {
		got, ok := protobufFieldNumber(reflect.StructField{Name: "F", Tag: tc.tag})
		if !ok || got != tc.want {
			t.Fatalf("%s: got (%d, %v), want (%d, true)", tc.name, got, ok, tc.want)
		}
	}

	// Reject missing tags, non-positive numbers, and values above MaxValidNumber or MaxInt32.
	invalidCases := []struct {
		name string
		tag  reflect.StructTag
	}{
		{name: "missing", tag: ``},
		{name: "zero", tag: `protobuf:"bytes,0,opt,name=zero"`},
		{name: "negative", tag: `protobuf:"bytes,-1,opt,name=neg"`},
		{name: "non-numeric", tag: `protobuf:"bytes,abc,opt,name=bad"`},
		{name: "above-max-valid", tag: `protobuf:"varint,536870912,opt,name=over"`},
		{name: "int32-overflow", tag: `protobuf:"varint,2147483648,opt,name=overflow"`},
		{name: "uint32-max", tag: `protobuf:"varint,4294967295,opt,name=u32max"`},
	}
	for _, tc := range invalidCases {
		got, ok := protobufFieldNumber(reflect.StructField{Name: "F", Tag: tc.tag})
		if ok || got != 0 {
			t.Fatalf("%s: got (%d, %v), want (0, false)", tc.name, got, ok)
		}
	}
}
