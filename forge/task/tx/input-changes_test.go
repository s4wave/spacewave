package task_tx

import (
	"slices"
	"strconv"
	"testing"

	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// inputValue returns an input with the World object key as its value.
func inputValue(name, key string) *forge_value.Value {
	return forge_value.NewValueWithWorldObjectSnapshot(name, &forge_value.WorldObjectSnapshot{Key: key})
}

// TestApplyInputChanges checks changes set, add and delete inputs by name in
// order, and that a change to what is there already changes nothing.
func TestApplyInputChanges(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changes []*forge_value.Value
		want    []string
		dirty   bool
	}{
		{"same", []*forge_value.Value{inputValue("b", "1")}, []string{"a=1", "b=1", "c=1"}, false},
		{"set", []*forge_value.Value{inputValue("b", "2")}, []string{"a=1", "b=2", "c=1"}, true},
		{"add twice", []*forge_value.Value{inputValue("d", "1"), inputValue("d", "2")}, []string{"a=1", "b=1", "c=1", "d=2"}, true},
		{"delete, then set the moved input", []*forge_value.Value{{Name: "a"}, inputValue("c", "2")}, []string{"b=1", "c=2"}, true},
		{"delete the last, then add it", []*forge_value.Value{{Name: "c"}, inputValue("c", "3")}, []string{"a=1", "b=1", "c=3"}, true},
		{"delete all", []*forge_value.Value{{Name: "a"}, {Name: "b"}, {Name: "c"}}, nil, true},
	} {
		// Apply the changes to three inputs.
		set := &forge_target.ValueSet{Inputs: []*forge_value.Value{inputValue("a", "1"), inputValue("b", "1"), inputValue("c", "1")}}
		dirty := applyInputChanges(set, tc.changes)

		// Compare the inputs by name.
		var got []string
		for _, input := range set.GetInputs() {
			got = append(got, input.GetName()+"="+input.GetWorldObjectSnapshot().GetKey())
		}
		slices.Sort(got)
		if dirty != tc.dirty || !slices.Equal(got, tc.want) {
			t.Errorf("%s: inputs %v, dirty %v, want %v, %v", tc.name, got, dirty, tc.want, tc.dirty)
		}
	}
}

// BenchmarkApplyInputChanges changes every input of a set and of one ten times
// the size.
func BenchmarkApplyInputChanges(b *testing.B) {
	for _, count := range []int{500, 5000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			// Build the inputs and two changes of each.
			set := &forge_target.ValueSet{}
			var changes [2][]*forge_value.Value
			for i := range count {
				name := "input-" + strconv.Itoa(i)
				set.Inputs = append(set.Inputs, inputValue(name, "start"))
				changes[0] = append(changes[0], inputValue(name, "one"))
				changes[1] = append(changes[1], inputValue(name, "two"))
			}

			// Switch between them.
			for i := 0; b.Loop(); i++ {
				applyInputChanges(set, changes[i%2])
			}
		})
	}
}
