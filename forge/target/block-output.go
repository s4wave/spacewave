package forge_target

import (
	"errors"

	"github.com/s4wave/spacewave/db/block"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// IsNil checks if the object is nil.
func (o *Output) IsNil() bool {
	return o == nil
}

// Validate validates the Output object.
func (o *Output) Validate() error {
	if o.GetOutputType() == OutputType_OutputType_UNKNOWN {
		// assume empty
		return nil
	}
	if err := o.GetOutputType().validate(false); err != nil {
		return err
	}
	switch o.GetOutputType() {
	case OutputType_OutputType_VALUE:
		if err := o.GetValue().Validate(true); err != nil {
			return err
		}
	case OutputType_OutputType_EXEC:
		if o.GetExecOutput() == "" {
			return errors.New("exec_output: name must be specified")
		}
	}
	return nil
}

// ApplySubBlock applies a sub-block change with a field id.
func (o *Output) ApplySubBlock(id uint32, next block.SubBlock) error {
	switch id {
	case 4:
		if next == nil {
			o.Value = nil
			return nil
		}
		v, ok := next.(*forge_value.Value)
		if !ok {
			return block.ErrUnexpectedType
		}
		o.Value = v
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (o *Output) GetSubBlocks() map[uint32]block.SubBlock {
	return map[uint32]block.SubBlock{4: o.GetValue()}
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (o *Output) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	switch id {
	case 4:
		return func(create bool) block.SubBlock {
			n := o.GetValue()
			if n == nil && create {
				n = &forge_value.Value{}
				o.Value = n
			}
			return n
		}
	}
	return nil
}

// _ is a type assertion.
var _ block.BlockWithSubBlocks = (*Output)(nil)
