package packahead

import (
	"os"

	"github.com/s4wave/spacewave/db/packfile/packahead/packtable"
)

// TableEnv selects the table that locates a Log's values when set before Open.
// "fill" fills a new table at every Open and keeps none in Options.TableFile.
// "map" does so with a Go map, as before packtable.Table replaced it.
const TableEnv = "SPACEWAVE_PACKAHEAD_TABLE"

// tableFill and tableMap are the values of TableEnv.
const (
	tableFill = "fill"
	tableMap  = "map"
)

// locationTable locates a Log's values. The Log's lock guards it, except that
// Open calls load from several goroutines at once and nothing else meanwhile.
type locationTable interface {
	// Get returns the location of k's value, and whether the table has one.
	Get(k packtable.Key) (packtable.Location, bool)
	// Put locates k's value at loc, replacing any earlier location.
	Put(k packtable.Key, loc packtable.Location)
	// Delete forgets k's value and reports whether the table located it.
	Delete(k packtable.Key) bool
	// Len returns how many values the table locates.
	Len() int
	// Load locates every entry. Where the table already locates a key, the
	// higher pack stays.
	Load(entries []packtable.Entry)
}

// minPackEntries is how many values a pack is taken to hold at least when a new
// table chooses its width. Splits make room for the rest.
const minPackEntries = 16

// newLocationTable returns an empty table for the values of packs packs.
func newLocationTable(packs int) locationTable {
	if os.Getenv(TableEnv) == tableMap {
		return &mapTable{locations: make(map[packtable.Key]mapLocation)}
	}
	return packtable.New(packs * minPackEntries)
}
