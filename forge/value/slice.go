package forge_value

import (
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// ValueSlice is a slice of values.
type ValueSlice []*Value

// GetValuesNames returns a sorted slice of all value names.
func GetValuesNames(values ...ValueSlice) []string {
	// Return nil when there are no value sets to inspect.
	if len(values) == 0 {
		return nil
	}

	// Collect each unseen value name across all value sets.
	allNames := make([]string, 0, len(values[0]))
	seenNames := make(map[string]struct{}, len(values[0]))
	for _, valueSet := range values {
		for _, value := range valueSet {
			valueName := value.GetName()
			if valueName == "" {
				continue
			}
			_, isSeen := seenNames[valueName]
			if isSeen {
				continue
			}
			seenNames[valueName] = struct{}{}
			allNames = append(allNames, valueName)
		}
	}
	slices.Sort(allNames)
	return allNames
}

// Clone clones the slice of values.
func (v ValueSlice) Clone() ValueSlice {
	out := make(ValueSlice, len(v))
	for i := range out {
		out[i] = v[i].Clone()
	}
	return out
}

// RemoveUnknown filters any values with an empty name or type.
func (v ValueSlice) RemoveUnknown() ValueSlice {
	for i := 0; i < len(v); i++ {
		outp := v[i]
		if outp.GetValueType() == 0 || outp.GetName() == "" {
			v[i] = v[len(v)-1]
			v[len(v)-1] = nil
			v = v[:len(v)-1]
			i--
		}
	}
	return v
}

// Validate checks all values in the slice.
func (v ValueSlice) Validate(allowEmptyName, checkDupe, checkSort bool) error {
	m := make(map[string]int)
	for i, val := range v {
		if err := val.Validate(allowEmptyName); err != nil {
			return errors.Wrapf(err, "values[%d]", i)
		}
		if checkDupe {
			name := val.GetName()
			if oi, ok := m[name]; ok {
				return errors.Wrapf(
					errors.Wrapf(ErrDuplicateValueName, "%q", name),
					"values[%d] and values[%d]", oi, i,
				)
			}
			m[name] = i
		}
	}
	if checkSort && !block.IsNamedSubBlocksSorted(v) {
		return errors.New("values: must be sorted by name")
	}
	return nil
}

// BuildValueMap constructs a ValueMap from the ValueSlice.
func (v ValueSlice) BuildValueMap(checkDupe, cloneObjs bool) (ValueMap, error) {
	m := make(map[string]*Value)
	for _, val := range v {
		valName := val.GetName()
		if valName == "" {
			return nil, ErrEmptyValueName
		}
		if checkDupe {
			if _, ok := m[valName]; ok {
				return nil, errors.Wrap(ErrDuplicateValueName, valName)
			}
		}
		if cloneObjs {
			val = val.Clone()
		}
		m[valName] = val
	}
	return m, nil
}

// SortByName sorts the value slice by name.
func (v ValueSlice) SortByName() {
	block.SortNamedSubBlocks(v)
}

// Merge applies a second set of values, replacing the value of each name
// it repeats in place and appending the rest, so each name appears once. It
// writes into v's backing array.
// Large value pointer sets are not expected.
// Any large data-set should be held under a block DAG structure.
func (v ValueSlice) Merge(vals ValueSlice) ValueSlice {
	// Index the existing values by name.
	var doSort bool
	m := make(map[string]int)
	for exi, ex := range v {
		m[ex.GetName()] = exi
	}

	// Replace matching values and append the rest, marking a needed sort.
	for _, val := range vals {
		// A held name keeps its place with the new value.
		valName := val.GetName()
		if exi, exOk := m[valName]; exOk {
			v[exi] = val
			continue
		}

		// A new name goes at the end until the sort.
		m[valName] = len(v)
		v = append(v, val)
		doSort = true
	}
	if doSort {
		v.SortByName()
	}
	return v
}

// Equals compares two sets of values for equality.
func (v ValueSlice) Equals(ot ValueSlice) bool {
	if len(v) != len(ot) {
		return false
	}
	if !block.IsNamedSubBlocksSorted(v) || !block.IsNamedSubBlocksSorted(ot) {
		added, removed, changed := v.Compare(ot)
		return len(added)+len(removed)+len(changed) == 0
	}
	for i := range ot {
		if !v[i].Equals(ot[i]) {
			return false
		}
	}
	return true
}

// Compare returns the added, removed, and changed values.
func (v ValueSlice) Compare(b ValueSlice) (added []*Value, removed []*Value, changed []*Value) {
	return block.CompareNamedSubBlocks(v, b)
}
