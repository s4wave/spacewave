package bldr_manifest

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/sbset"
)

// NewManifestBundleBlock constructs a new ManifestBundle block.
func NewManifestBundleBlock() block.Block {
	return &ManifestBundle{}
}

// UnmarshalManifestBundle unmarshals a ManifestBundle block from the cursor.
func UnmarshalManifestBundle(ctx context.Context, bcs *block.Cursor) (*ManifestBundle, error) {
	return block.UnmarshalBlock[ManifestBundle](ctx, bcs)
}

// NewManifestBundleEntryKey builds a ObjectKey for an entry in a bundle.
func NewManifestBundleEntryKey(bundleObjKey string, meta *ManifestMeta) (string, error) {
	b := meta.MarshalB58()
	return bundleObjKey + "/" + b, nil
}

// IsNil checks if the object is nil.
func (m *ManifestBundle) IsNil() bool {
	return m == nil
}

// Validate validates the ManifestBundle.
func (m *ManifestBundle) Validate() error {
	for i, manifestRef := range m.GetManifestRefs() {
		if err := manifestRef.Validate(); err != nil {
			return errors.Wrapf(err, "manifest_refs[%d]", i)
		}
	}
	if err := m.GetTimestamp().Validate(true); err != nil {
		return err
	}
	return nil
}

// ApplySubBlock applies a sub-block change with a field id.
func (m *ManifestBundle) ApplySubBlock(id uint32, next block.SubBlock) error {
	// no-op
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (m *ManifestBundle) GetSubBlocks() map[uint32]block.SubBlock {
	v := make(map[uint32]block.SubBlock)
	v[1] = sbset.NewSubBlockSet(&m.ManifestRefs, nil)
	return v
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (m *ManifestBundle) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	switch id {
	case 1:
		return func(create bool) block.SubBlock {
			return sbset.NewSubBlockSet(&m.ManifestRefs, nil)
		}
	}
	return nil
}

// _ is a type assertion
var (
	_ block.Block              = (*ManifestBundle)(nil)
	_ block.BlockWithSubBlocks = (*ManifestBundle)(nil)
)
