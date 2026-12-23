package mysql

import (
	"errors"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/tx"
)

// TableCount returns the count of tables in the database.
func (d *Database) TableCount() int {
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	return len(d.root.GetTables())
}

// CreateTable creates the table with the given name and schema. If a table
// with that name already exists, returns sql.ErrTableAlreadyExists.
func (d *Database) CreateTable(ctx *sql.Context, name string, schema sql.PrimaryKeySchema, collation sql.CollationID, comment string) error {
	// Hold the catalog of a writable database until its record is in place.
	if d.readOnly {
		return tx.ErrNotWrite
	}
	d.mtx.Lock()
	defer d.mtx.Unlock()

	// Require an unused table name before inserting its database record.
	if _, _, nsbOk := d.nsbs.LookupByName(name); nsbOk {
		return sql.ErrTableAlreadyExists.New(name)
	}

	// Insert the named table record into the database root.
	ics, ok := d.root.InsertTable(name, nil, d.bcs)
	if !ok {
		return sql.ErrTableAlreadyExists.New(name)
	}

	// Build the table schema at the inserted table root reference.
	d.bcs.SetBlock(d.root, true)
	ics = ics.FollowRef(2, nil)
	_, _, err := BuildTable(ctx, ics, name, schema, collation, comment, d.format)
	return err
}

// DropTable deletes a table, if it exists. The name may differ in case from the
// stored one, as in GetTableInsensitive.
func (d *Database) DropTable(ctx *sql.Context, name string) error {
	// Hold the catalog of a writable database until the table is gone.
	if d.readOnly {
		return tx.ErrNotWrite
	}
	d.mtx.Lock()
	defer d.mtx.Unlock()

	// Remove the table's record under its stored name.
	record, _, err := d.lookupTableLocked(name)
	if err != nil {
		return err
	}
	if record == nil {
		return sql.ErrTableNotFound.New(name)
	}

	// Remove the record under its stored name.
	stored := record.GetName()
	if !d.nsbs.RemoveByName(stored) {
		return sql.ErrTableNotFound.New(name)
	}

	// Drop the open handle, whose held writes must not reach the commit, and
	// mark the database dirty.
	delete(d.tbls, stored)
	d.MarkDirty()
	return nil
}

// RenameTable renames a table from oldName to newName as given. It returns
// sql.ErrTableAlreadyExists when a table named newName exists.
func (d *Database) RenameTable(ctx *sql.Context, oldName, newName string) error {
	// Refuse a name in use.
	d.mtx.RLock()
	_, _, ok := d.nsbs.LookupByName(newName)
	d.mtx.RUnlock()
	if ok {
		return sql.ErrTableAlreadyExists.New(newName)
	}

	// TODO: rename the record.
	return errors.New("TODO rename table")
}

// _ is a type assertion
var (
	_ sql.TableCreator = (*Database)(nil)
	_ sql.TableDropper = (*Database)(nil)
	_ sql.TableRenamer = (*Database)(nil)
)
