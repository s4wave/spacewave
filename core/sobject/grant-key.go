package sobject

import (
	"bytes"

	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
)

// minBlockEncKeyLen is the shortest block-encryption key BlockEncKey returns.
const minBlockEncKeyLen = 16

// BlockEncKey returns a copy of the symmetric key of the grant's
// block-encryption transform step, or nil when the grant carries none. The
// step config may be JSON or binary encoded.
func (g *SOGrantInner) BlockEncKey() []byte {
	for _, step := range g.GetTransformConf().GetSteps() {
		// Skip steps other than a non-empty block-encryption config.
		data := step.GetConfig()
		if step.GetId() != transform_blockenc.ConfigID || len(data) == 0 {
			continue
		}

		// Decode the step by its self-describing encoding.
		conf := &transform_blockenc.Config{}
		var err error
		if data[0] == '{' {
			err = conf.UnmarshalJSON(data)
		} else {
			err = conf.UnmarshalVT(data)
		}
		if err != nil {
			continue
		}

		// Return a copy of a key long enough to derive from.
		if key := conf.GetKey(); len(key) >= minBlockEncKeyLen {
			return bytes.Clone(key)
		}
	}
	return nil
}
