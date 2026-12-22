package mysql

import "testing"

// inTableFormats runs test on tables stored in each format.
func inTableFormats(t *testing.T, test func(t *testing.T, format TableFormat)) {
	for _, format := range []TableFormat{
		TableFormat_TABLE_FORMAT_ROW_BLOCKS,
		TableFormat_TABLE_FORMAT_PAGES,
	} {
		t.Run(format.String(), func(t *testing.T) { test(t, format) })
	}
}
