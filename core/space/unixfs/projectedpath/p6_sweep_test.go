package projectedpath

import "testing"

func TestParseRejectsEmptyOrEscapedSlashSharedObjectID(t *testing.T) {
	cases := []string{
		"u/0/so//foo",
		"u/0/so/a%2Fb/foo",
		"u/0/so/%2e%2e/foo",
		"u/0/so/./foo",
	}
	for _, tc := range cases {
		got, err := Parse(tc)
		if err == nil {
			t.Fatalf("Parse(%q) = %+v, want error", tc, got)
		}
	}

	got, err := Parse("u/2/so/space-1/dir/file.txt")
	if err != nil {
		t.Fatalf("Parse valid path failed: %v", err)
	}
	if got.SessionIdx != 2 || got.SharedObjectID != "space-1" || got.Path != "u/2/so/space-1/dir/file.txt" {
		t.Fatalf("unexpected parsed path: %+v", got)
	}
}
