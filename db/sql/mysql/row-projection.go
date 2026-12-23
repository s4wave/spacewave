package mysql

import (
	"slices"

	"github.com/dolthub/go-mysql-server/sql"
)

// rowProjection places some columns of a table in the rows a read returns. It
// never changes. A nil projection stands for whole rows.
type rowProjection struct {
	// ordinals are the table columns to decode, in the order of the row.
	ordinals []int
	// returned counts the leading ones that the caller reads. A lookup compares
	// the others.
	returned int
	// positions gives the first place of each table column in the row, or -1 for
	// a column to skip.
	positions []int
	// repeats are the places of columns that an earlier place holds too.
	repeats []int
}

// newRowProjection places the columns at ordinals of a table with width columns.
// The first returned ones are the caller's.
func newRowProjection(ordinals []int, returned, width int) *rowProjection {
	// Skip every column but those named.
	p := &rowProjection{ordinals: ordinals, returned: returned, positions: make([]int, width)}
	for i := range p.positions {
		p.positions[i] = -1
	}

	// Place each column once.
	for i, ord := range ordinals {
		if p.positions[ord] >= 0 {
			p.repeats = append(p.repeats, i)
			continue
		}
		p.positions[ord] = i
	}
	return p
}

// with returns the projection with the columns at ordinals added for comparison.
func (p *rowProjection) with(ordinals []int) *rowProjection {
	// Whole rows hold every column.
	if p == nil {
		return nil
	}

	// Add the columns that the caller does not read.
	every := p.ordinals
	for _, ord := range ordinals {
		if p.position(ord) < 0 {
			every = append(every[:len(every):len(every)], ord)
		}
	}
	if len(every) == len(p.ordinals) {
		return p
	}
	return newRowProjection(every, p.returned, len(p.positions))
}

// position returns the place in the row of the table column at ord, or -1 when
// the row lacks it.
func (p *rowProjection) position(ord int) int {
	if p == nil {
		return ord
	}
	return p.positions[ord]
}

// ordinal returns the table column at place i of the row.
func (p *rowProjection) ordinal(i int) int {
	if p == nil {
		return i
	}
	return p.ordinals[i]
}

// newRow returns a row to decode into, for a table with width columns.
func (p *rowProjection) newRow(width int) sql.Row {
	if p != nil {
		width = len(p.ordinals)
	}
	return make(sql.Row, width)
}

// repeat copies the decoded values of row to the places that repeat them.
func (p *rowProjection) repeat(row sql.Row) {
	if p == nil {
		return
	}
	for _, i := range p.repeats {
		row[i] = row[p.positions[p.ordinals[i]]]
	}
}

// result returns the caller's part of row.
func (p *rowProjection) result(row sql.Row) sql.Row {
	if p == nil {
		return row
	}
	return slices.Clip(row[:p.returned])
}
