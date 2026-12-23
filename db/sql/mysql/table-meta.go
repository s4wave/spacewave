package mysql

import (
	"hash/maphash"
	"slices"
	"strings"
	"sync"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/expression"
	"github.com/dolthub/go-mysql-server/sql/types"
)

// tableMeta is what a table's definition says about its columns and indexes,
// resolved once. It never changes, so every handle, transaction and revision of a
// table with that definition shares it.
type tableMeta struct {
	// name is the SQL table name.
	name string
	// definition holds the fields of the table root that the rest derives from.
	definition *TableRoot
	// schema holds the columns and the positions of the primary key. The engine
	// may change the columns it is given, so it gets those of newSchema.
	schema sql.PrimaryKeySchema
	// ordinals gives the position of each column by its name as stored.
	ordinals map[string]int
	// autoIncIdx is the index of the auto-increment column plus one.
	autoIncIdx int
	// rowKey encodes the columns that identify a row: the primary key, or every
	// column of a table without one.
	rowKey *keyColumns
	// primary describes the primary key, or is nil without one.
	primary *indexMeta
	// secondary describes the secondary indexes in the order of the table root.
	secondary []*indexMeta
}

// indexMeta is the resolved definition of one index. It never changes.
type indexMeta struct {
	// table describes the index's table.
	table *tableMeta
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

	// key encodes the indexed columns. It is nil when err is set.
	key *keyColumns
	// err reports an index column that the table lacks.
	err error
	// ordered reports for each column whether keys hold its whole values in SQL
	// order.
	ordered []bool
	// places gives the place in the key of each table column among the leading
	// ones whose values a page table's keys give back, or -1 for any other.
	places []int
	// expressions are the indexed columns as the planner names them.
	expressions []sql.ColumnExpressionType
	// prefixes are the key prefix lengths, or zero for whole values.
	prefixes []uint16
}

// maxTableMetas bounds the definitions that a tableMetaCache holds.
const maxTableMetas = 1024

// tableMetaCache holds the resolved definitions of recently used tables.
type tableMetaCache struct {
	// seed is the seed of the hashes.
	seed maphash.Seed
	// mtx guards byHash.
	mtx sync.RWMutex
	// byHash holds one definition for each hash.
	byHash map[uint64]*tableMeta
}

// newTableMetaCache constructs an empty cache.
func newTableMetaCache() *tableMetaCache {
	return &tableMetaCache{seed: maphash.MakeSeed(), byHash: make(map[uint64]*tableMeta)}
}

// tableMetas is the process's cache, which every store shares.
var tableMetas = newTableMetaCache()

// resolve returns the resolved definition of the table that root stores. It
// compares definitions instead of roots, because each commit stores another root
// and seldom another definition.
func (c *tableMetaCache) resolve(name string, root *TableRoot) (*tableMeta, error) {
	// Hash the names. A hit compares the whole definition.
	var hash maphash.Hash
	hash.SetSeed(c.seed)
	_, _ = hash.WriteString(name)
	for _, column := range root.GetTableSchema().GetColumns() {
		_ = hash.WriteByte(0)
		_, _ = hash.WriteString(column.GetName())
	}
	for _, index := range root.GetIndexes() {
		_ = hash.WriteByte(1)
		_, _ = hash.WriteString(index.GetName())
	}
	key := hash.Sum64()

	// Share the definition when a table resolved it before.
	c.mtx.RLock()
	meta := c.byHash[key]
	c.mtx.RUnlock()
	if meta != nil && meta.name == name && sameDefinition(meta.definition, root) {
		return meta, nil
	}

	// Resolve it, and make room for it by dropping any other.
	meta, err := newTableMeta(name, root)
	if err != nil {
		return nil, err
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if _, ok := c.byHash[key]; !ok && len(c.byHash) >= maxTableMetas {
		for other := range c.byHash {
			delete(c.byHash, other)
			break
		}
	}
	c.byHash[key] = meta
	return meta, nil
}

// sameDefinition reports whether two table roots define the same table, whatever
// rows they store.
func sameDefinition(a, b *TableRoot) bool {
	return a.GetFormat() == b.GetFormat() &&
		slices.Equal(a.GetPrimaryKeyOrdinals(), b.GetPrimaryKeyOrdinals()) &&
		a.GetTableSchema().EqualVT(b.GetTableSchema()) &&
		slices.EqualFunc(a.GetIndexes(), b.GetIndexes(), func(a, b *TableIndex) bool {
			return a.GetName() == b.GetName() && a.GetUnique() == b.GetUnique() && a.GetComment() == b.GetComment() &&
				slices.EqualFunc(a.GetColumns(), b.GetColumns(), (*TableIndexColumn).EqualVT)
		})
}

// newTableMeta resolves the definition in root. It keeps no part of root, which a
// write transaction changes in place.
func newTableMeta(name string, root *TableRoot) (*tableMeta, error) {
	// Copy the definition without the trees.
	definition := &TableRoot{
		Format:             root.GetFormat(),
		PrimaryKeyOrdinals: slices.Clone(root.GetPrimaryKeyOrdinals()),
		TableSchema:        root.GetTableSchema().CloneVT(),
	}
	for _, index := range root.GetIndexes() {
		copied := &TableIndex{Name: index.GetName(), Unique: index.GetUnique(), Comment: index.GetComment()}
		for _, column := range index.GetColumns() {
			copied.Columns = append(copied.Columns, column.CloneVT())
		}
		definition.Indexes = append(definition.Indexes, copied)
	}

	// Decode the columns and the primary key.
	schema, err := definition.GetTableSchema().ToSqlSchema()
	if err != nil {
		return nil, err
	}
	primary := make([]int, len(definition.PrimaryKeyOrdinals))
	for i, ord := range definition.PrimaryKeyOrdinals {
		primary[i] = int(ord)
	}
	meta := &tableMeta{
		name:       name,
		definition: definition,
		schema:     sql.NewPrimaryKeySchema(schema, primary...),
		ordinals:   make(map[string]int, len(schema)),
	}

	// Find the columns by name, and the first auto-increment column.
	for i, column := range schema {
		if _, ok := meta.ordinals[column.Name]; !ok {
			meta.ordinals[column.Name] = i
		}
		if column.AutoIncrement && meta.autoIncIdx == 0 {
			meta.autoIncIdx = i + 1
		}
	}

	// Resolve the row key and the primary index.
	if len(meta.schema.PkOrdinals) == 0 {
		every := make([]int, len(schema))
		for i := range every {
			every[i] = i
		}
		meta.rowKey = meta.keyColumns(every, nil)
	} else {
		columns := make([]*TableIndexColumn, len(meta.schema.PkOrdinals))
		for i, ord := range meta.schema.PkOrdinals {
			columns[i] = &TableIndexColumn{Name: schema[ord].Name}
		}
		meta.primary = meta.newIndexMeta(&TableIndex{Name: "PRIMARY", Columns: columns, Unique: true})
		meta.primary.primary = true
		meta.rowKey = meta.keyColumns(meta.schema.PkOrdinals, nil)
	}

	// Resolve the secondary indexes.
	for _, index := range definition.GetIndexes() {
		meta.secondary = append(meta.secondary, meta.newIndexMeta(index))
	}
	return meta, nil
}

// newIndexMeta resolves an index of the table, whose columns are resolved.
func (m *tableMeta) newIndexMeta(index *TableIndex) *indexMeta {
	// Describe each column to the planner and to readers of the index's keys.
	columns := index.GetColumns()
	meta := &indexMeta{
		table:       m,
		name:        index.GetName(),
		columns:     columns,
		unique:      index.GetUnique(),
		comment:     index.GetComment(),
		ordered:     make([]bool, len(columns)),
		expressions: make([]sql.ColumnExpressionType, len(columns)),
		prefixes:    make([]uint16, len(columns)),
		places:      slices.Repeat([]int{-1}, len(m.schema.Schema)),
	}
	ordinals, readable := make([]int, len(columns)), 0
	for i, indexed := range columns {
		// Remember a missing column for whoever encodes a key. The planner
		// matches its name to no column.
		ord, ok := m.columnOrdinal(indexed.GetName())
		if !ok {
			if meta.err == nil {
				meta.err = sql.ErrKeyColumnDoesNotExist.New(indexed.GetName())
			}
			meta.expressions[i] = sql.ColumnExpressionType{Expression: m.name + "." + indexed.GetName(), Type: types.Null}
			continue
		}
		ordinals[i] = ord

		// Record what the keys hold of the column.
		column, length := m.schema.Schema[ord], indexed.GetLength()
		whole := length == 0
		meta.ordered[i] = whole && m.definition.GetFormat().ordersType(column.Type)
		if whole && readable == i && readableKeyType(column.Type) {
			meta.places[ord] = i
			readable++
		}
		if length > 0 && length <= int64(^uint16(0)) {
			meta.prefixes[i] = uint16(length) //nolint:gosec // the bounds above protect the conversion.
		}

		// Name the column as the planner does.
		field := expression.NewGetFieldWithTable(ord, 0, column.Type, "", m.name, column.Name, column.Nullable)
		meta.expressions[i] = sql.ColumnExpressionType{Expression: field.String(), Type: column.Type}
	}

	// Resolve the key's columns when the table has them all.
	if meta.err == nil {
		meta.key = m.keyColumns(ordinals, columns)
	}
	return meta
}

// newSchema returns a copy of the table's columns that the engine may change.
func (m *tableMeta) newSchema() sql.PrimaryKeySchema {
	// Copy the columns into one allocation.
	columns := make([]sql.Column, len(m.schema.Schema))
	schema := make(sql.Schema, len(columns))
	for i, column := range m.schema.Schema {
		columns[i] = *column
		schema[i] = &columns[i]

		// The planner resolves these expressions in place.
		columns[i].Default = copyDefault(column.Default)
		columns[i].Generated = copyDefault(column.Generated)
		columns[i].OnUpdate = copyDefault(column.OnUpdate)
	}
	return sql.PrimaryKeySchema{Schema: schema, PkOrdinals: slices.Clone(m.schema.PkOrdinals)}
}

// copyDefault returns a copy of value, or nil for nil.
func copyDefault(value *sql.ColumnDefaultValue) *sql.ColumnDefaultValue {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// columnOrdinal finds a column using SQL's case-insensitive names.
func (m *tableMeta) columnOrdinal(name string) (int, bool) {
	// Look for the name as stored.
	if ord, ok := m.ordinals[name]; ok {
		return ord, true
	}

	// Compare it with each column's.
	for i, column := range m.schema.Schema {
		if strings.EqualFold(column.Name, name) {
			return i, true
		}
	}
	return 0, false
}

// indexNamed finds an index, the primary one included, using SQL's
// case-insensitive names. It returns nil when there is none.
func (m *tableMeta) indexNamed(name string) *indexMeta {
	if m.primary != nil && strings.EqualFold(m.primary.name, name) {
		return m.primary
	}
	for _, index := range m.secondary {
		if strings.EqualFold(index.name, name) {
			return index
		}
	}
	return nil
}
