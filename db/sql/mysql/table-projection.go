package mysql

import (
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/kvtx"
)

// projectedTable reads some of a table's columns. Everything but its rows and
// their schema is the table's own, so it sees each write the table holds.
type projectedTable struct {
	*Table
	// names are the columns as the engine named them.
	names []string
	// projection places the columns in the order of names.
	projection *rowProjection
	// schema describes the rows the table returns.
	schema sql.Schema
}

// WithProjections returns the table narrowed to the named columns, or the whole
// table for nil. No names select rows without columns.
func (t *Table) WithProjections(_ *sql.Context, names []string) (sql.Table, error) {
	// Return the table itself when nothing narrows it.
	if names == nil {
		return t, nil
	}

	// Resolve the columns once for every row.
	ordinals := make([]int, len(names))
	schema := make(sql.Schema, len(names))
	for i, name := range names {
		ord, ok := t.columnOrdinal(name)
		if !ok {
			return nil, sql.ErrTableColumnNotFound.New(t.name, name)
		}
		ordinals[i] = ord
		schema[i] = t.schema.Schema[ord]
	}
	return &projectedTable{
		Table:      t,
		names:      names,
		projection: newRowProjection(ordinals, len(ordinals), len(t.schema.Schema)),
		schema:     schema,
	}, nil
}

// Projections returns nil because the table returns every column.
func (t *Table) Projections() []string {
	return nil
}

// Projections returns the columns the table returns.
func (p *projectedTable) Projections() []string {
	return p.names
}

// Schema returns the columns the table returns.
func (p *projectedTable) Schema(*sql.Context) sql.Schema {
	return p.schema
}

// IndexedAccess returns the narrowed table, which reads its own lookups.
func (p *projectedTable) IndexedAccess(*sql.Context, sql.IndexLookup) sql.IndexedTable {
	return p
}

// PartitionRows returns the narrowed rows of a partition.
func (p *projectedTable) PartitionRows(ctx *sql.Context, part sql.Partition) (sql.RowIter, error) {
	return p.partitionRows(ctx, part, p.projection)
}

// CoversColumns reports whether the index's entries hold every named column, so
// a lookup reads no rows.
func (idx *tableIndex) CoversColumns(names []string) bool {
	// Reading the primary index reads the rows, which hold every column.
	if idx.primary {
		return true
	}

	// Resolve the columns the entries must hold.
	ordinals := make([]int, len(names))
	for i, name := range names {
		ord, ok := idx.indexMeta.table.columnOrdinal(name)
		if !ok {
			return false
		}
		ordinals[i] = ord
	}
	return idx.entryColumns(ordinals) != nil
}

// entryColumns describes the table columns that a read takes from an index's
// entries.
type entryColumns struct {
	// indexed are the positions of the leading index columns up to the last one
	// read, in key order.
	indexed []int
	// primary are the positions of the leading primary key columns up to the last
	// one that the read takes from the row key, in key order.
	primary []int
}

// entryColumns returns how to read the columns at ordinals from the entries of a
// secondary index, or nil when the entries do not hold them all. Any entry
// stands for its row, so a read of no columns takes nothing more from it.
func (m *indexMeta) entryColumns(ordinals []int) *entryColumns {
	// Take nothing from the entry for no columns.
	held := &entryColumns{}
	if len(ordinals) == 0 {
		return held
	}

	// Only page tables end an entry with values that read back.
	if m.err != nil || m.table.definition.GetFormat() != TableFormat_TABLE_FORMAT_PAGES {
		return nil
	}

	// Find each column in the index's own values, or else in the row key.
	for _, ord := range ordinals {
		if at := m.places[ord]; at >= 0 {
			held.indexed = m.key.ordinals[:max(len(held.indexed), at+1)]
			continue
		}
		primary := m.table.primary
		if primary == nil || primary.places[ord] < 0 {
			return nil
		}
		held.primary = primary.key.ordinals[:max(len(held.primary), primary.places[ord]+1)]
	}
	return held
}

// read sets the values that projection places in row from the index entry that
// it stands on. It reports false when a value in the entry may differ from the
// stored one, so the caller must read the row.
func (c *entryColumns) read(format TableFormat, schema sql.Schema, projection *rowProjection, row sql.Row, it kvtx.BlockIterator) (bool, error) {
	// Read the indexed values.
	key := it.Key()
	if exact, err := readKey(schema, projection, row, c.indexed, key); err != nil || !exact {
		return false, err
	}
	if len(c.primary) == 0 {
		projection.repeat(row)
		return true, nil
	}

	// Read the row key's values.
	value, err := it.Value()
	if err != nil {
		return false, err
	}
	rowKey, err := format.indexedRowKey(key, value)
	if err != nil {
		return false, err
	}
	exact, err := readKey(schema, projection, row, c.primary, rowKey)
	projection.repeat(row)
	return exact, err
}

// _ is a type assertion.
var (
	_ sql.ProjectedTable = (*Table)(nil)
	_ sql.ProjectedTable = (*projectedTable)(nil)
	_ sql.IndexedTable   = (*projectedTable)(nil)
)
