package forge_target

import (
	"github.com/s4wave/spacewave/db/block"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// IsNil checks if the object is nil.
func (i *Input) IsNil() bool {
	return i == nil
}

// Validate validates the Input object.
func (i *Input) Validate() error {
	// Accept the empty input, or require a supported input type.
	if i.GetInputType() == InputType_InputType_UNKNOWN {
		// assume empty
		return nil
	}

	if err := i.GetInputType().validate(false); err != nil {
		return err
	}

	// Validate the arguments belonging to the selected input type.
	switch i.GetInputType() {
	case InputType_InputType_VALUE:
		if err := i.GetValue().Validate(true); err != nil {
			return err
		}
	case InputType_InputType_WORLD:
		if err := i.GetWorld().validate(); err != nil {
			return err
		}
	case InputType_InputType_WORLD_OBJECT:
		if err := i.GetWorldObject().validate(); err != nil {
			return err
		}
	case InputType_InputType_TASK_OUTPUT:
		if err := i.GetTaskOutput().validate(); err != nil {
			return err
		}
	}
	return nil
}

// ApplySubBlock applies a sub-block change with a field id.
func (i *Input) ApplySubBlock(id uint32, next block.SubBlock) error {
	switch id {
	case 4:
		if next == nil {
			i.Value = nil
			return nil
		}
		v, ok := next.(*forge_value.Value)
		if !ok {
			return block.ErrUnexpectedType
		}
		i.Value = v
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (i *Input) GetSubBlocks() map[uint32]block.SubBlock {
	return map[uint32]block.SubBlock{4: i.GetValue()}
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (i *Input) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	switch id {
	case 4:
		return func(create bool) block.SubBlock {
			n := i.GetValue()
			if n == nil && create {
				n = &forge_value.Value{}
				i.Value = n
			}
			return n
		}
	}
	return nil
}

// _ is a type assertion.
var _ block.BlockWithSubBlocks = (*Input)(nil)
