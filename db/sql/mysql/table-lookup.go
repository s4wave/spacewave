package mysql

import (
	"bytes"
	"io"
	"slices"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

// tableLookupPartition is the one partition of an index lookup. Its rows are
// read as the engine asks for them, in the order of the index's keys.
type tableLookupPartition struct {
	// index is the index the lookup reads.
	index *tableIndex
	// ordinals are the table positions of the index columns.
	ordinals []int
	// ranges are the entries to read. They ascend and do not overlap.
	ranges []lookupRange
	// reverse reads the ranges and their entries from the greatest key down.
	reverse bool
}

// Key identifies the single logical partition of an index lookup.
func (p *tableLookupPartition) Key() []byte {
	return []byte("lookup")
}

// lookupRange is a range of index entries and the values its rows must hold.
type lookupRange struct {
	keyRange
	// single marks a complete primary key or unique non-null tuple, which has at
	// most one entry.
	single bool
	// points are the leading column values of each SQL range the entries serve.
	// A row must hold those of one of them.
	points []sql.Row
}

// LookupPartitions resolves a lookup to the index entries that can match it.
// Each SQL range selects the entries under its leading equality columns, within
// a span of the next column when that column's keys sort in SQL order. A lookup
// with a range that selects no entries that way scans the table.
func (t *Table) LookupPartitions(ctx *sql.Context, lookup sql.IndexLookup) (sql.PartitionIter, error) {
	// Require ranges supported by the declared index.
	index, ok := lookup.Index.(*tableIndex)
	if !ok {
		return nil, ErrUnexpectedType
	}
	ranges, ok := lookup.Ranges.(sql.MySQLRangeCollection)
	if !ok {
		return nil, ErrUnexpectedType
	}
	ordinals, err := t.indexColumnOrdinals(index.columns)
	if err != nil {
		return nil, err
	}

	// Encode the leading points and the next column's span of each range.
	part := &tableLookupPartition{index: index, ordinals: ordinals, reverse: lookup.IsReverse}
	for _, r := range ranges {
		values := leadingPoints(ctx, r)
		n := len(values)
		var span keySpan
		if index.spanColumn(ctx, r) {
			span = t.root.GetFormat().spanOf(ctx, t.schema.Schema[ordinals[n]].Type, r[n])
		} else if n == 0 {
			return NewTablePartitionIter(t), nil
		}
		prefix, hasNull, err := t.encodeColumns(ctx, ordinals[:n], values, index.columns[:n])
		if sql.ErrLengthBeyondLimit.Is(err) || sql.ErrConvertToDecimalLimit.Is(err) {
			// No stored value equals one that its column cannot hold.
			continue
		}
		if err != nil {
			// A scan compares a value that the column's type cannot represent and
			// decides by the comparison. Read every entry the points before it
			// select, in order, and leave the rest to the engine's filter.
			values, prefix, hasNull = t.encodablePoints(ctx, ordinals, values, index.columns)
			n, span = len(values), keySpan{}
		}

		// Keep the ranges that can hold an entry.
		entries := lookupRange{
			keyRange: span.keys(prefix),
			single:   n == len(index.columns) && (index.primary || index.unique && !hasNull),
			points:   []sql.Row{values},
		}
		if !entries.empty() {
			part.ranges = append(part.ranges, entries)
		}
	}

	// Read each entry once, in order.
	part.ranges = mergeLookupRanges(part.ranges)
	return sql.PartitionsToPartitionIter(part), nil
}

// encodablePoints returns the leading values that convert to their columns'
// types, their encoded key, and whether one of them is NULL. It is called with
// values that do not all convert.
func (t *Table) encodablePoints(ctx *sql.Context, ordinals []int, values sql.Row, columns []*TableIndexColumn) (sql.Row, []byte, bool) {
	for n := len(values) - 1; n > 0; n-- {
		prefix, hasNull, err := t.encodeColumns(ctx, ordinals[:n], values[:n], columns[:n])
		if err == nil {
			return values[:n], prefix, hasNull
		}
	}
	return nil, nil, false
}

// comparedWith returns ordinals with the columns that the lookup's ranges fix to
// points added.
func (p *tableLookupPartition) comparedWith(ordinals []int) []int {
	// Count the leading columns that some range fixes.
	points := 0
	for _, entries := range p.ranges {
		for _, values := range entries.points {
			points = max(points, len(values))
		}
	}

	// Add those that the caller does not read. Keep the result non-nil, because
	// nil stands for every column.
	only := append(make([]int, 0, len(ordinals)+points), ordinals...)
	for _, ord := range p.ordinals[:points] {
		if !slices.Contains(only, ord) {
			only = append(only, ord)
		}
	}
	return only
}

// mergeLookupRanges sorts ranges by key and joins those that share entries.
// SQL ranges that do not overlap can still share entries, because rounding a
// bound to the column's type or indexing a prefix of a value widens a range.
func mergeLookupRanges(ranges []lookupRange) []lookupRange {
	// Order the ranges by their first key.
	slices.SortFunc(ranges, func(a, b lookupRange) int { return bytes.Compare(a.start, b.start) })

	// Extend the last range while the next one begins inside it.
	merged := ranges[:0]
	for _, next := range ranges {
		if len(merged) == 0 || !merged[len(merged)-1].contains(next.start) {
			merged = append(merged, next)
			continue
		}
		last := &merged[len(merged)-1]
		last.single = last.single && next.single
		last.points = append(last.points, next.points...)
		if last.end != nil && (next.end == nil || bytes.Compare(next.end, last.end) > 0) {
			last.end = next.end
		}
	}
	return merged
}

// tableLookupIter reads the rows of a lookup one at a time. Memory does not grow
// with the number of rows, and a caller that stops early reads only the entries
// it consumed. Rows read from page trees are as they were when the iterator
// opened, so a statement may change the rows it reads.
type tableLookupIter struct {
	// table decodes the rows and checks them against its schema.
	table *Table
	// part describes the lookup.
	part *tableLookupPartition
	// ranges are the ranges the iterator has not finished, in key order.
	ranges []lookupRange
	// within is set once the iterator has sought the range it is reading.
	within bool

	// entryTree and entries read the index.
	entryTree kvtx.BlockTx
	entries   kvtx.BlockIterator
	// rowTree and rows read the rows that a secondary index's entries name. They
	// are nil for the primary index, whose entries are the rows.
	rowTree kvtx.BlockTx
	rows    kvtx.BlockIterator

	// ordinals are the columns to return, or nil for whole rows.
	ordinals []int
	// only are the columns to decode: the returned ones and those that matches
	// compares. It is nil when ordinals is.
	only []int
	// held reads those columns from the index's entries, or is nil when the
	// entries lack some of them.
	held *entryColumns
	// scratch is the row that held reads into, reused for every entry.
	scratch sql.Row
}

// lookupRows returns an iterator over the values at ordinals of the rows of
// part, or over whole rows for nil ordinals.
func (t *Table) lookupRows(ctx *sql.Context, part *tableLookupPartition, ordinals []int) (sql.RowIter, error) {
	// Open the tree that stores every row.
	partition, err := t.rowPartition()
	if err != nil {
		return nil, err
	}
	rowTree, err := partition.BuildTreeTx(GetDbContext(ctx), false)
	if err != nil {
		return nil, err
	}
	iter := &tableLookupIter{table: t, part: part, ranges: slices.Clone(part.ranges), ordinals: ordinals}

	// Decode only the columns that the caller or a comparison uses, from the
	// index's entries when they hold them.
	if ordinals != nil {
		iter.only = part.comparedWith(ordinals)
		if !part.index.primary {
			iter.held = part.index.entryColumns(iter.only)
			iter.scratch = make(sql.Row, len(t.schema.Schema))
		}
	}

	// Walk the rows themselves for the primary index, or the entries of a
	// secondary index beside them.
	if part.index.primary {
		iter.entryTree = rowTree
	} else {
		iter.rowTree = rowTree
		iter.rows = rowTree.BlockIterate(GetDbContext(ctx), nil, true, false)
		iter.entryTree, err = t.indexTree(ctx, t.indexByName(part.index.name), false)
		if err != nil {
			iter.close()
			return nil, err
		}
	}
	iter.entries = iter.entryTree.BlockIterate(GetDbContext(ctx), nil, true, part.reverse)

	// Row block trees change in place, so a write transaction reads all of the
	// rows before its statement changes any.
	if t.root.GetFormat() != TableFormat_TABLE_FORMAT_PAGES && !t.bcs.GetTransaction().IsReadOnly() {
		rows, err := sql.RowIterToRows(ctx, iter)
		if err != nil {
			return nil, err
		}
		return sql.RowsToRowIter(rows...), nil
	}
	return iter, nil
}

// Next returns the next matching row, or io.EOF after the last one.
func (i *tableLookupIter) Next(ctx *sql.Context) (sql.Row, error) {
	for {
		// Move to the next entry of the lookup.
		found, err := i.advance()
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, io.EOF
		}

		// Return its row when the row holds the values looked up.
		row, err := i.row(ctx)
		if err != nil {
			return nil, err
		}
		matches, err := i.matches(ctx, row)
		if err != nil {
			return nil, err
		}
		if matches {
			return projectRow(row, i.ordinals), nil
		}
	}
}

// advance moves to the next entry within the ranges, or returns false after the
// last one.
func (i *tableLookupIter) advance() (bool, error) {
	for len(i.ranges) != 0 {
		// Take the first unfinished range in the direction of the walk.
		next := 0
		if i.part.reverse {
			next = len(i.ranges) - 1
		}
		entries := &i.ranges[next]

		// Seek the range, or step within it.
		if !i.within {
			if err := entries.seek(i.entries, i.part.reverse); err != nil {
				return false, err
			}
		} else if !entries.single {
			i.entries.Next()
		}
		if err := i.entries.Err(); err != nil {
			return false, err
		}

		// Stand on the entry unless the range has ended.
		if (!i.within || !entries.single) && i.entries.Valid() && entries.contains(i.entries.Key()) {
			i.within = true
			return true, nil
		}
		i.ranges = slices.Delete(i.ranges, next, next+1)
		i.within = false
	}
	return false, nil
}

// row decodes the row that the current entry names, or the columns the lookup
// reads of it. The next call may reuse a row without all of its columns.
func (i *tableLookupIter) row(ctx *sql.Context) (sql.Row, error) {
	// An entry of the primary index is the row.
	if i.rows == nil {
		return i.table.iteratorRow(GetDbContext(ctx), ctx, i.entries, i.only)
	}

	// Read the columns from the entry when it holds them.
	format := i.table.root.GetFormat()
	value, err := i.entries.Value()
	if err != nil {
		return nil, err
	}
	if i.held != nil {
		exact, err := i.held.read(format, i.table.schema.Schema, i.scratch, i.entries.Key(), value)
		if err != nil {
			return nil, err
		}
		if exact {
			return i.scratch, nil
		}
	}

	// Find the row that the entry names.
	key, err := format.indexedRowKey(i.entries.Key(), value)
	if err != nil {
		return nil, err
	}
	if err := i.rows.Seek(key); err != nil {
		return nil, err
	}
	if err := i.rows.Err(); err != nil {
		return nil, err
	}
	if !i.rows.Valid() || !bytes.Equal(i.rows.Key(), key) {
		return nil, errors.Errorf("index %s names a row that table %s lacks (key %x)", i.part.index.name, i.table.name, key)
	}
	return i.table.iteratorRow(GetDbContext(ctx), ctx, i.rows, i.only)
}

// matches reports whether row holds the leading values of one of the SQL ranges
// that its entry serves. Prefix indexes and coerced probes find entries of
// other values too.
func (i *tableLookupIter) matches(ctx *sql.Context, row sql.Row) (bool, error) {
	// Take the range that advance stands in.
	entries := i.ranges[0]
	if i.part.reverse {
		entries = i.ranges[len(i.ranges)-1]
	}

	// Compare the leading columns with each range's values.
	for _, values := range entries.points {
		equal := true
		for n := 0; equal && n < len(values); n++ {
			ord := i.part.ordinals[n]
			cmp, err := i.table.schema.Schema[ord].Type.Compare(ctx, row[ord], values[n])
			if err != nil {
				return false, err
			}
			equal = cmp == 0
		}
		if equal {
			return true, nil
		}
	}
	return false, nil
}

// Close releases the iterators and their read transactions.
func (i *tableLookupIter) Close(*sql.Context) error {
	i.close()
	return nil
}

// close releases whatever the iterator has opened.
func (i *tableLookupIter) close() {
	// Close the iterators before the trees they read.
	if i.entries != nil {
		i.entries.Close()
	}
	if i.rows != nil {
		i.rows.Close()
	}

	// Return the trees to their tables.
	if i.entryTree != nil {
		i.entryTree.Discard()
	}
	if i.rowTree != nil {
		i.rowTree.Discard()
	}
}

// _ is a type assertion.
var (
	_ sql.Partition = (*tableLookupPartition)(nil)
	_ sql.RowIter   = (*tableLookupIter)(nil)
)
