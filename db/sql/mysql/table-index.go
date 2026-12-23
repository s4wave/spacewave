package mysql

import (
	"io"
	"strings"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/expression"
	"github.com/pkg/errors"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/tx"
)

// tableIndex describes a stored equality index to the SQL planner.
type tableIndex struct {
	// table supplies the indexed column types and stored roots.
	table *Table
	// name identifies the index within the table.
	name string
	// columns contains indexed columns in key order.
	columns []*TableIndexColumn
	// unique indicates that non-null tuples identify at most one row.
	unique bool
	// comment is the index's SQL comment.
	comment string
	// primary selects the row tree instead of a secondary reference tree.
	primary bool
}

// IndexedAccess returns a table that resolves equality lookups through stored keys.
func (t *Table) IndexedAccess(ctx *sql.Context, lookup sql.IndexLookup) sql.IndexedTable {
	return t
}

// GetIndexes returns primary-key and secondary index metadata for planning.
func (t *Table) GetIndexes(ctx *sql.Context) ([]sql.Index, error) {
	indexes := make([]sql.Index, 0, len(t.root.GetIndexes())+1)
	if len(t.schema.PkOrdinals) != 0 {
		cols := make([]*TableIndexColumn, len(t.schema.PkOrdinals))
		for i, ord := range t.schema.PkOrdinals {
			cols[i] = &TableIndexColumn{Name: t.schema.Schema[ord].Name}
		}
		indexes = append(indexes, &tableIndex{
			table:   t,
			name:    "PRIMARY",
			columns: cols,
			unique:  true,
			primary: true,
		})
	}
	for _, index := range t.root.GetIndexes() {
		indexes = append(indexes, &tableIndex{
			table:   t,
			name:    index.GetName(),
			columns: index.GetColumns(),
			unique:  index.GetUnique(),
			comment: index.GetComment(),
		})
	}
	return indexes, nil
}

// PreciseMatch reports whether IndexedAccess can replace predicate filters.
func (t *Table) PreciseMatch() bool {
	return false
}

// CreateIndex builds a secondary tree from the existing rows.
func (t *Table) CreateIndex(ctx *sql.Context, def sql.IndexDef) error {
	// Require an unused index name and a supported secondary-index constraint.
	if def.Name == "" {
		return errors.New("index name is empty")
	}
	if def.IsPrimary() {
		return sql.ErrDuplicateKey.New(def.Name)
	}
	if def.IsFullText() || def.IsSpatial() || def.IsVector() {
		return errors.Errorf("unsupported index constraint for %q", def.Name)
	}
	if t.indexByName(def.Name) != nil || strings.EqualFold(def.Name, "PRIMARY") {
		return sql.ErrDuplicateKey.New(def.Name)
	}

	// Resolve the index columns against the table schema.
	cols := make([]*TableIndexColumn, len(def.Columns))
	for i, col := range def.Columns {
		if _, ok := t.columnOrdinal(col.Name); !ok {
			return sql.ErrKeyColumnDoesNotExist.New(col.Name)
		}
		cols[i] = &TableIndexColumn{Name: col.Name, Length: col.Length}
	}

	// Construct the secondary-index metadata from the requested definition. Its
	// tree matches the table's format.
	impl, err := t.root.GetFormat().kvImplType()
	if err != nil {
		return err
	}
	index := &TableIndex{
		Name:     def.Name,
		Columns:  cols,
		Unique:   def.IsUnique(),
		Comment:  def.Comment,
		KeyValue: kvtx_block.NewKeyValueStore(impl),
	}

	// Build beside the table so failure cannot leave a partial index. The build
	// copies the table's blocks, so its held trees apply their writes first.
	if err := t.settleTrees(GetDbContext(ctx)); err != nil {
		return err
	}
	build, err := t.beginBuild(GetDbContext(ctx), true)
	if err != nil {
		return err
	}

	// Add the index and its entries, and publish the table with them.
	next := build.next
	next.root.Indexes = append(next.root.Indexes, index)
	next.bcs.SetBlock(next.root, true)
	if err := next.populateIndex(ctx, index); err != nil {
		return err
	}
	return build.publish(GetDbContext(ctx))
}

// populateIndex builds the entries of a new index and refuses duplicate unique
// values. The page format sorts the entries and builds the tree once. The row
// block format sets them one at a time.
func (t *Table) populateIndex(ctx *sql.Context, index *TableIndex) error {
	// Sort the entries of a page table and build the tree from them.
	if t.root.GetFormat() == TableFormat_TABLE_FORMAT_PAGES {
		sort, err := t.newIndexSort(index, sortBudget)
		if err != nil {
			return err
		}
		defer sort.close()
		if err := t.eachRow(ctx, func(row sql.Row, rowKey []byte) error {
			return sort.add(ctx, row, rowKey)
		}); err != nil {
			return err
		}
		return sort.build(ctx)
	}

	// Set each entry after checking that no row holds its unique value.
	tree, err := t.indexTree(ctx, index, true)
	if err != nil {
		return err
	}
	defer tree.Discard()
	return t.eachRow(ctx, func(row sql.Row, rowKey []byte) error {
		// Encode the entry and reject one that a unique value already has.
		key, unique, err := t.secondaryKey(ctx, index, row, rowKey)
		if err != nil {
			return err
		}
		if unique {
			exists, err := tree.Exists(GetDbContext(ctx), key)
			if err != nil {
				return err
			}
			if exists {
				return sql.ErrDuplicateEntry.New(index.GetName())
			}
		}
		return tree.Set(GetDbContext(ctx), key, t.root.GetFormat().indexValue(rowKey, unique))
	})
}

// eachRow calls fn with every stored row and its key, in key order. The key is
// valid only during the call.
func (t *Table) eachRow(ctx *sql.Context, fn func(row sql.Row, rowKey []byte) error) error {
	// Open the partition that stores every row.
	part, err := t.rowPartition()
	if err != nil {
		return err
	}
	tree, err := part.BuildTreeTx(GetDbContext(ctx), false)
	if err != nil {
		return err
	}
	rows, err := NewTablePartitionRowIter(GetDbContext(ctx), tree, t)
	if err != nil {
		tree.Discard()
		return err
	}
	defer rows.Close(ctx)

	// Visit the rows until the walk ends.
	for {
		row, rowKey, err := rows.NextWithKey(ctx)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(row, rowKey); err != nil {
			return err
		}
	}
}

// DropIndex removes a secondary tree and its definition.
func (t *Table) DropIndex(ctx *sql.Context, indexName string) error {
	// Refuse a read transaction, whose table root other readers share.
	if t.bcs.GetTransaction().IsReadOnly() {
		return tx.ErrNotWrite
	}

	// Find the index by its name and remove it.
	for i, index := range t.root.GetIndexes() {
		if strings.EqualFold(index.GetName(), indexName) {
			// Apply the held trees' writes: their cursors are about to move.
			if err := t.settleTrees(GetDbContext(ctx)); err != nil {
				return err
			}

			// Retain surviving cursor graphs before changing their positional IDs.
			container := t.bcs.FollowSubBlock(8)
			children, err := container.GetAllRefs(true)
			if err != nil {
				return err
			}
			container.ClearAllRefs()
			t.root.Indexes = append(t.root.Indexes[:i], t.root.Indexes[i+1:]...)

			// Reattach each surviving tree at its new index-set position.
			for id, child := range children {
				if int(id) == i {
					continue
				}
				next := id
				if int(id) > i {
					next--
				}
				if err := child.SetAsSubBlock(next, container); err != nil {
					return err
				}
			}
			t.bcs.SetBlock(t.root, true)
			return nil
		}
	}
	return errors.Errorf("index %q not found", indexName)
}

// RenameIndex renames secondary index metadata.
func (t *Table) RenameIndex(ctx *sql.Context, fromIndexName string, toIndexName string) error {
	// Refuse a read transaction, whose table root other readers share.
	if t.bcs.GetTransaction().IsReadOnly() {
		return tx.ErrNotWrite
	}

	// Require an unused secondary-index name.
	if strings.EqualFold(toIndexName, "PRIMARY") || t.indexByName(toIndexName) != nil {
		return sql.ErrDuplicateKey.New(toIndexName)
	}

	// Locate the secondary index being renamed.
	index := t.indexByName(fromIndexName)
	if index == nil {
		return errors.Errorf("index %q not found", fromIndexName)
	}

	// Publish the new index name in the dirty table root.
	index.Name = toIndexName
	t.bcs.SetBlock(t.root, true)
	return nil
}

// indexByName resolves a secondary index using SQL's case-insensitive names.
func (t *Table) indexByName(name string) *TableIndex {
	for _, index := range t.root.GetIndexes() {
		if strings.EqualFold(index.GetName(), name) {
			return index
		}
	}
	return nil
}

// indexColumnOrdinals resolves index column names to their table positions.
func (t *Table) indexColumnOrdinals(columns []*TableIndexColumn) ([]int, error) {
	ords := make([]int, len(columns))
	for i, col := range columns {
		ord, ok := t.columnOrdinal(col.GetName())
		if !ok {
			return nil, sql.ErrKeyColumnDoesNotExist.New(col.GetName())
		}
		ords[i] = ord
	}
	return ords, nil
}

// columnOrdinal finds a column using SQL's case-insensitive names.
func (t *Table) columnOrdinal(name string) (int, bool) {
	for i, col := range t.schema.Schema {
		if strings.EqualFold(col.Name, name) {
			return i, true
		}
	}
	return 0, false
}

// ID returns the index name.
func (idx *tableIndex) ID() string {
	return idx.name
}

// Database returns an empty name because the index belongs to its table alone.
func (idx *tableIndex) Database() string {
	return ""
}

// Table returns the name of the indexed table.
func (idx *tableIndex) Table() string {
	return idx.table.name
}

// Expressions returns the indexed column expressions as strings.
func (idx *tableIndex) Expressions() []string {
	exprs := idx.expressions()
	out := make([]string, len(exprs))
	for i, expr := range exprs {
		out[i] = expr.String()
	}
	return out
}

// IsUnique reports whether the index rejects duplicate keys.
func (idx *tableIndex) IsUnique() bool {
	return idx.unique
}

// IsSpatial reports false because spatial indexes are not supported.
func (idx *tableIndex) IsSpatial() bool {
	return false
}

// IsFullText reports false because full-text indexes are not supported.
func (idx *tableIndex) IsFullText() bool {
	return false
}

// IsVector reports false because vector indexes are not supported.
func (idx *tableIndex) IsVector() bool {
	return false
}

// Comment returns the index comment.
func (idx *tableIndex) Comment() string {
	return idx.comment
}

// IndexType returns BTREE, the type MySQL reports for an ordered index.
func (idx *tableIndex) IndexType() string {
	return "BTREE"
}

// IsGenerated reports false because every index is declared by the user.
func (idx *tableIndex) IsGenerated() bool {
	return false
}

// ColumnExpressionTypes returns each indexed expression with its type.
func (idx *tableIndex) ColumnExpressionTypes(ctx *sql.Context) []sql.ColumnExpressionType {
	exprs := idx.expressions()
	out := make([]sql.ColumnExpressionType, len(exprs))
	for i, expr := range exprs {
		out[i] = sql.ColumnExpressionType{
			Expression: expr.String(),
			Type:       expr.Type(ctx),
		}
	}
	return out
}

// CanSupport accepts ranges that fix the index's leading columns to points,
// optionally followed by a span of the next column when its keys sort in SQL
// order (see ordersType), and the NULL-excluding probe a null-safe join plans
// with before it binds a key. Later columns may select any span: a lookup walks
// the keys under the encoded points within the span, and the engine filters the
// rest because PreciseMatch is false. Other predicates use table scans.
func (idx *tableIndex) CanSupport(ctx *sql.Context, ranges ...sql.Range) bool {
	for _, r := range ranges {
		mysqlRange, ok := r.(sql.MySQLRange)
		if !ok || len(mysqlRange) != len(idx.columns) {
			return false
		}
		if len(leadingPoints(ctx, mysqlRange)) != 0 || idx.spanColumn(ctx, mysqlRange) {
			continue
		}
		for _, column := range mysqlRange {
			if !isNotNullRange(column) {
				return false
			}
		}
	}
	return true
}

// spanColumn reports whether r selects a span of the column after its leading
// points that the index walks as a span of keys.
func (idx *tableIndex) spanColumn(ctx *sql.Context, r sql.MySQLRange) bool {
	n := len(leadingPoints(ctx, r))
	return n != len(r) && idx.ordersColumn(idx.columns[n])
}

// leadingPoints returns the values of the leading columns r fixes to one SQL
// value each, stopping at the first column that selects a span.
func leadingPoints(ctx *sql.Context, r sql.MySQLRange) sql.Row {
	var values sql.Row
	for _, column := range r {
		value, ok := pointValue(ctx, column)
		if !ok {
			break
		}
		values = append(values, value)
	}
	return values
}

// pointValue returns the one SQL value a range column selects, or false when
// the column selects a span.
func pointValue(ctx *sql.Context, column sql.MySQLRangeColumnExpr) (any, bool) {
	// NULL is a point only when both cuts select NULL itself.
	if _, ok := column.LowerBound.(sql.BelowNull); ok {
		_, ok := column.UpperBound.(sql.AboveNull)
		return nil, ok
	}

	// Closed equal lower and upper bounds identify one SQL value.
	lower, lowerOK := column.LowerBound.(sql.Below)
	upper, upperOK := column.UpperBound.(sql.Above)
	if !lowerOK || !upperOK {
		return nil, false
	}
	cmp, err := column.Typ.Compare(ctx, lower.Key, upper.Key)
	if err != nil || cmp != 0 {
		return nil, false
	}
	return lower.Key, true
}

// isNotNullRange reports whether the column selects every non-NULL value.
func isNotNullRange(column sql.MySQLRangeColumnExpr) bool {
	_, lowerOK := column.LowerBound.(sql.AboveNull)
	_, upperOK := column.UpperBound.(sql.AboveAll)
	return lowerOK && upperOK
}

// Order reports that lookups return rows in ascending order of the index
// columns, with NULL first, when the keys of every column sort in SQL order.
func (idx *tableIndex) Order(*sql.Context) sql.IndexOrder {
	for _, column := range idx.columns {
		if !idx.ordersColumn(column) {
			return sql.IndexOrderNone
		}
	}
	return sql.IndexOrderAsc
}

// Reversible reports that a lookup can read the index from its greatest key
// down.
func (idx *tableIndex) Reversible(*sql.Context) bool {
	return true
}

// ordersColumn reports whether the index's keys hold whole values of column in
// SQL order.
func (idx *tableIndex) ordersColumn(column *TableIndexColumn) bool {
	ord, ok := idx.table.columnOrdinal(column.GetName())
	return ok && column.GetLength() == 0 && idx.table.root.GetFormat().ordersType(idx.table.schema.Schema[ord].Type)
}

// CanSupportOrderBy reports false because the index does not order rows by the
// distance of a vector, the one expression the engine asks about.
func (idx *tableIndex) CanSupportOrderBy(expr sql.Expression) bool {
	return false
}

// PrefixLengths returns the key prefix length of each column, or zero for the
// whole value.
func (idx *tableIndex) PrefixLengths() []uint16 {
	out := make([]uint16, len(idx.columns))
	for i, col := range idx.columns {
		if col.GetLength() > 0 && col.GetLength() <= int64(^uint16(0)) {
			out[i] = uint16(col.GetLength()) //nolint:gosec // the explicit positive uint16 bound protects the MySQL prefix field.
		}
	}
	return out
}

// expressions returns planner fields for the index's ordered column list.
func (idx *tableIndex) expressions() []sql.Expression {
	exprs := make([]sql.Expression, len(idx.columns))
	for i, indexCol := range idx.columns {
		ord, _ := idx.table.columnOrdinal(indexCol.GetName())
		col := idx.table.schema.Schema[ord]
		exprs[i] = expression.NewGetFieldWithTable(
			ord,
			0,
			col.Type,
			"",
			idx.table.name,
			col.Name,
			col.Nullable,
		)
	}
	return exprs
}

// _ is a type assertion.
var _ sql.OrderedIndex = (*tableIndex)(nil)
