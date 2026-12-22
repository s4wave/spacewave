package mysql

import (
	"slices"

	"github.com/dolthub/go-mysql-server/sql"
)

// projectedTable reads some of a table's columns. Everything but its rows and
// their schema is the table's own, so it sees each write the table holds.
type projectedTable struct {
	*Table
	// names are the columns as the engine named them.
	names []string
	// ordinals are the columns' positions in the table, in the order of names.
	ordinals []int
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
	projected := &projectedTable{
		Table:    t,
		names:    names,
		ordinals: make([]int, len(names)),
		schema:   make(sql.Schema, len(names)),
	}
	for i, name := range names {
		ord, ok := t.columnOrdinal(name)
		if !ok {
			return nil, sql.ErrTableColumnNotFound.New(t.name, name)
		}
		projected.ordinals[i] = ord
		projected.schema[i] = t.schema.Schema[ord]
	}
	return projected, nil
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
	return p.partitionRows(ctx, part, p.ordinals)
}

// projectRow returns the values of row at ordinals, or row itself for nil
// ordinals.
func projectRow(row sql.Row, ordinals []int) sql.Row {
	if ordinals == nil {
		return row
	}
	projected := make(sql.Row, len(ordinals))
	for i, ord := range ordinals {
		projected[i] = row[ord]
	}
	return projected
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
		ord, ok := idx.table.columnOrdinal(name)
		if !ok {
			return false
		}
		ordinals[i] = ord
	}
	return idx.entryColumns(ordinals) != nil
}

// entryColumns describes the table columns that an index's entries hold.
type entryColumns struct {
	// indexed are the positions of the index columns, in key order.
	indexed []int
	// primary are the positions of the primary key's columns, in key order. It
	// is empty when a read needs none of them.
	primary []int
}

// entryColumns returns how to read the columns at ordinals from the entries of a
// secondary index, or nil when the entries do not hold them all.
func (idx *tableIndex) entryColumns(ordinals []int) *entryColumns {
	// Only page tables end an entry with values that read back.
	table := idx.table
	if table.root.GetFormat() != TableFormat_TABLE_FORMAT_PAGES {
		return nil
	}

	// Require whole values of every indexed column.
	held := &entryColumns{indexed: make([]int, len(idx.columns))}
	for i, column := range idx.columns {
		ord, ok := table.columnOrdinal(column.GetName())
		if !ok || column.GetLength() != 0 || !readableKeyType(table.schema.Schema[ord].Type) {
			return nil
		}
		held.indexed[i] = ord
	}

	// Find the remaining columns in the row key.
	for _, ord := range ordinals {
		if slices.Contains(held.indexed, ord) {
			continue
		}
		if !slices.Contains(table.schema.PkOrdinals, ord) {
			return nil
		}
		held.primary = table.schema.PkOrdinals
	}

	// Require whole values of the row key's columns when it supplies any.
	for _, ord := range held.primary {
		if !readableKeyType(table.schema.Schema[ord].Type) {
			return nil
		}
	}
	return held
}

// read sets row's values from an index entry. It reports false when a value in
// the entry may differ from the stored one, so the caller must read the row.
func (c *entryColumns) read(format TableFormat, schema sql.Schema, row sql.Row, key, value []byte) (bool, error) {
	// Read the indexed values.
	if exact, err := readKey(schema, row, c.indexed, key); err != nil || !exact {
		return false, err
	}
	if len(c.primary) == 0 {
		return true, nil
	}

	// Read the row key's values.
	rowKey, err := format.indexedRowKey(key, value)
	if err != nil {
		return false, err
	}
	return readKey(schema, row, c.primary, rowKey)
}

// _ is a type assertion.
var (
	_ sql.ProjectedTable = (*Table)(nil)
	_ sql.ProjectedTable = (*projectedTable)(nil)
	_ sql.IndexedTable   = (*projectedTable)(nil)
)
