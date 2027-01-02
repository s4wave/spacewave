package paper_pdf

import (
	"bytes"
	"strconv"
	"testing"

	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
)

// TestRoundTrip verifies that Read returns the pages Write stored, unchanged,
// even when a picture contains the text of a PDF object, and that every entry
// of the table points at its object.
func TestRoundTrip(t *testing.T) {
	// Write a gray and a color page.
	pages := []*Page{
		{Info: &paper_scanner.Page{Width: 2550, Height: 3300, Resolution: 300, DataSize: 47}, JPEG: []byte("<</Type/XObject/Subtype/Image>>stream\nendstream")},
		{Info: &paper_scanner.Page{Width: 850, Height: 1100, Resolution: 100, ColorMode: paper_scanner.ColorMode_COLOR_MODE_COLOR, DataSize: 3}, JPEG: []byte{0xff, 0xd8, 0xff}},
	}
	var out bytes.Buffer
	if err := Write(&out, pages); err != nil {
		t.Fatal(err)
	}

	// Read them back.
	got, err := Read(out.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(pages) {
		t.Fatalf("read %d pages, want %d", len(got), len(pages))
	}
	for i := range pages {
		if !got[i].Info.EqualVT(pages[i].Info) || !bytes.Equal(got[i].JPEG, pages[i].JPEG) {
			t.Fatalf("page %d = %v, want %v", i, got[i].Info, pages[i].Info)
		}
	}
	if !bytes.Contains(out.Bytes(), []byte("/MediaBox[0 0 612 792]")) {
		t.Fatal("a Letter scan is not a Letter page")
	}

	// Follow the table to each object.
	_, tail, _ := bytes.Cut(out.Bytes(), []byte("startxref\n"))
	start, err := strconv.Atoi(string(bytes.TrimSuffix(tail, []byte("\n%%EOF\n"))))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(out.Bytes()[start:], []byte("\n"))
	for number := 1; number <= 8; number++ {
		offset, err := strconv.Atoi(string(lines[2+number][:10]))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(out.Bytes()[offset:], []byte(strconv.Itoa(number)+" 0 obj\n")) {
			t.Fatalf("object %d is not at %d", number, offset)
		}
	}
}

// TestReadForeign verifies that Read refuses a PDF from another program and one
// cut short.
func TestReadForeign(t *testing.T) {
	if _, err := Read([]byte("%PDF-1.7\nanything")); err != ErrForeign {
		t.Fatalf("err = %v, want ErrForeign", err)
	}
	if _, err := Read([]byte(header)); err == nil || err == ErrForeign {
		t.Fatalf("err = %v, want a damaged document", err)
	}
}

// TestReadRejectsOverflowAndMissingAttributes verifies that Read rejects
// image dictionary attributes that exceed uint32 or are missing instead of
// truncating them.
func TestReadRejectsOverflowAndMissingAttributes(t *testing.T) {
	// Write a valid single-page PDF to mutate in each test case.
	var valid bytes.Buffer
	page := &Page{
		Info: &paper_scanner.Page{Width: 2550, Height: 3300, Resolution: 300, DataSize: 3},
		JPEG: []byte{0xff, 0xd8, 0xff},
	}
	if err := Write(&valid, []*Page{page}); err != nil {
		t.Fatal(err)
	}

	// Mutate each numeric attribute to overflow uint32, overflow uint64, or go missing.
	cases := []struct {
		name string
		old  string
		rep  string
	}{
		{name: "width-uint32-overflow", old: "/Width 2550", rep: "/Width 4294967297"},
		{name: "height-uint32-overflow", old: "/Height 3300", rep: "/Height 4294967297"},
		{name: "resolution-uint32-overflow", old: "/Resolution 300", rep: "/Resolution 4294967297"},
		{name: "width-uint64-overflow", old: "/Width 2550", rep: "/Width 99999999999999999999999"},
		{name: "resolution-missing", old: "/Resolution 300", rep: ""},
		{name: "length-missing", old: "/Length 3", rep: ""},
	}
	for _, tc := range cases {
		mutated := bytes.Replace(valid.Bytes(), []byte(tc.old), []byte(tc.rep), 1)
		if bytes.Equal(mutated, valid.Bytes()) {
			t.Fatalf("%s: test fixture did not contain %q", tc.name, tc.old)
		}
		if _, err := Read(mutated); err == nil {
			t.Fatalf("%s: Read succeeded on damaged attribute, want error", tc.name)
		}
	}
}
