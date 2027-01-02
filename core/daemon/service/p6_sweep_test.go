package service

import "testing"

func TestUnitPathRejectsTraversalLabel(t *testing.T) {
	badLabels := []string{
		"../evil",
		"a/b",
		`a\b`,
		"..",
		".",
		"bad\nlabel",
	}
	for _, label := range badLabels {
		for _, platform := range []Platform{PlatformDarwin, PlatformLinux} {
			got, err := UnitPath(Config{Label: label, Platform: platform}, "/home/user")
			if err == nil {
				t.Fatalf("UnitPath(label=%q, platform=%q) = %q, want error", label, platform, got)
			}
		}
	}
}

func TestQuoteSystemdArgEscapesDollarAndEmpty(t *testing.T) {
	if got := quoteSystemdArg(""); got != `""` {
		t.Fatalf("quoteSystemdArg(\"\") = %q, want `\"\"`", got)
	}
	if got := quoteSystemdArg("$HOME/space"); got != "$$HOME/space" {
		t.Fatalf("quoteSystemdArg(\"$HOME/space\") = %q, want \"$$HOME/space\"", got)
	}
}
