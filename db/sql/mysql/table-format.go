package mysql

import (
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/pkg/errors"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
)

// kvImplType returns the tree that stores rows and index entries in the format.
// It returns an error for a format this version cannot read.
func (f TableFormat) kvImplType() (kvtx_block.KVImplType, error) {
	switch f {
	case TableFormat_TABLE_FORMAT_ROW_BLOCKS:
		return kvtx_block.KVImplType_KV_IMPL_TYPE_IAVL, nil
	case TableFormat_TABLE_FORMAT_PAGES:
		return kvtx_block.KVImplType_KV_IMPL_TYPE_PAGE_TREE, nil
	default:
		return 0, errors.Errorf("table format %s is not supported", f.String())
	}
}

// newTableFormat returns the format of tables created in the store. Roots
// written before the format was recorded hold rows in blocks of their own.
func (n *Root) newTableFormat() TableFormat {
	if format := n.GetTableFormat(); format != TableFormat_TABLE_FORMAT_UNKNOWN {
		return format
	}
	return TableFormat_TABLE_FORMAT_ROW_BLOCKS
}

// newRowTree returns the empty tree that stores the rows of a table with schema.
// A page tree cuts its leaves for the schema's typical row, because row keys are
// short and would otherwise gather more rows in a page than it can hold.
func (f TableFormat) newRowTree(schema sql.Schema) (*kvtx_block.KeyValueStore, error) {
	// Resolve the tree of the format.
	impl, err := f.kvImplType()
	if err != nil {
		return nil, err
	}

	// Record the row size where the page boundaries depend on it.
	kvs := kvtx_block.NewKeyValueStore(impl)
	if impl == kvtx_block.KVImplType_KV_IMPL_TYPE_PAGE_TREE {
		kvs.PageTreeRoot = kvtx_block_pagetree.NewSizedRoot(typicalRowSize(schema))
	}
	return kvs, nil
}

const (
	// typicalNumberSize is the encoded size of a typical number, time or flag.
	typicalNumberSize = 9
	// typicalTextOverhead is the encoded size of a text column beside its bytes.
	typicalTextOverhead = 8
	// typicalTextLength is the length assumed for text declared at least as long.
	typicalTextLength = 24
	// typicalDocumentLength is the length assumed for TEXT, BLOB and JSON values.
	typicalDocumentLength = 64
)

// typicalRowSize estimates the encoded size of a row from its column types. The
// tree stores the estimate, so a later change here affects new trees alone.
func typicalRowSize(schema sql.Schema) int {
	size := 0
	for _, col := range schema {
		// Take the declared length of short text and a common length of the rest.
		n := typicalNumberSize
		if types.IsJSON(col.Type) || types.IsTextBlob(col.Type) {
			n = typicalTextOverhead + typicalDocumentLength
		} else if text, ok := col.Type.(sql.StringType); ok && text.IsStringType() {
			n = typicalTextOverhead + int(min(text.MaxCharacterLength(), typicalTextLength))
		}

		// Count a nullable column at half, since many of its values are NULL.
		if col.Nullable {
			n /= 2
		}
		size += n
	}
	return size
}
