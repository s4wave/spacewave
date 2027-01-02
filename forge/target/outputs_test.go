package forge_target

import (
	"strconv"
	"testing"

	forge_value "github.com/s4wave/spacewave/forge/value"
)

// execOutputs builds count outputs and the Execution values they take.
func execOutputs(count int) ([]*Output, []*forge_value.Value) {
	outputs := make([]*Output, count)
	values := make([]*forge_value.Value, count)
	for i := range count {
		name := "value-" + strconv.Itoa(i)
		outputs[i] = &Output{Name: "output-" + strconv.Itoa(i), OutputType: OutputType_OutputType_EXEC, ExecOutput: name}
		values[i] = forge_value.NewValueWithWorldObjectSnapshot(name, &forge_value.WorldObjectSnapshot{Key: name})
	}
	return outputs, values
}

// TestComputeOutputs checks each output takes the first Execution value of its
// name, without changing it, and is empty when there is none.
func TestComputeOutputs(t *testing.T) {
	// Repeat a name and leave one output without a value.
	outputs, values := execOutputs(3)
	values[2].Name = values[0].GetName()
	got, err := ComputeOutputs(outputs, values)
	if err != nil {
		t.Fatal(err)
	}

	// Check the outputs in name order.
	for i, want := range []string{"value-0", "value-1", ""} {
		if got[i].GetName() != outputs[i].GetName() || got[i].GetWorldObjectSnapshot().GetKey() != want {
			t.Errorf("output %d = %v, want %s from %q", i, got[i], outputs[i].GetName(), want)
		}
	}
	if values[0].GetName() != "value-0" {
		t.Errorf("the Execution value was renamed to %q", values[0].GetName())
	}
}

// BenchmarkComputeOutputs computes a set of outputs and ten times as many.
func BenchmarkComputeOutputs(b *testing.B) {
	for _, count := range []int{500, 5000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			outputs, values := execOutputs(count)
			for b.Loop() {
				if _, err := ComputeOutputs(outputs, values); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
