package forge_target

import (
	"github.com/pkg/errors"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// computeOutput computes the output value for a Execution output value, with the
// execution values by name.
//
// returns an empty value (Type=0) for any unset outputs.
func computeOutput(output *Output, execValues map[string]*forge_value.Value) (*forge_value.Value, error) {
	// Select the inline or execution value for the requested output.
	outpType := output.GetOutputType()
	var outpVal *forge_value.Value
	switch outpType {
	case OutputType_OutputType_VALUE:
		outpVal = output.GetValue().Clone()
	case OutputType_OutputType_EXEC:
		outpVal = execValues[output.GetExecOutput()].Clone()
	default:
		return nil, errors.Wrap(ErrUnknownOutputType, outpType.String())
	}

	// Apply the output name and validate any resolved value.
	if outpVal == nil {
		outpVal = &forge_value.Value{Name: output.GetName()}
	} else {
		outpVal.Name = output.GetName()
		if err := outpVal.Validate(true); err != nil {
			return nil, err
		}
	}

	return outpVal, nil
}

// ComputeOutputs computes the output set for a list of Execution output values.
func ComputeOutputs(outputs []*Output, execValues []*forge_value.Value) (forge_value.ValueSlice, error) {
	// Index the execution values. The first of a repeated name counts.
	byName := make(map[string]*forge_value.Value, len(execValues))
	for _, execVal := range execValues {
		if _, ok := byName[execVal.GetName()]; !ok {
			byName[execVal.GetName()] = execVal
		}
	}

	// Compute every output value from the execution results.
	var err error
	outpVals := make(forge_value.ValueSlice, len(outputs))
	for i, outp := range outputs {
		outpVals[i], err = computeOutput(outp, byName)
		if err != nil {
			return nil, errors.Wrap(err, outp.GetName())
		}
	}

	// Order the computed outputs by name.
	outpVals.SortByName()
	return outpVals, nil
}
