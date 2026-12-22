package mysql

import (
	"slices"
	"testing"
)

// TestCharRangeKeepsLowText reads a range that ends in a space through an index
// on a CHAR column, whose keys lack trailing spaces.
func TestCharRangeKeepsLowText(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		ctx, engine, _ := openEditorTestTable(t, format, "a",
			"CREATE TABLE a (id INT PRIMARY KEY, c CHAR(4), KEY (c))",
			"CREATE TABLE b (id INT PRIMARY KEY, c CHAR(4))",
			"INSERT INTO a VALUES (1, 'a\\t'), (2, 'a'), (3, 'b')", "INSERT INTO b SELECT * FROM a")
		for _, where := range []string{"c <= 'a '", "c < 'a '", "c BETWEEN 'a ' AND 'a  '", "c >= 'a '"} {
			indexed := queryRowStrings(t, ctx, engine, "SELECT id FROM a WHERE "+where)
			scanned := queryRowStrings(t, ctx, engine, "SELECT id FROM b WHERE "+where)
			if !slices.Equal(indexed, scanned) {
				t.Errorf("%s reads %v through the index, want %v", where, indexed, scanned)
			}
		}
	})
}
