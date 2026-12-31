//go:build !js

package spacewave_cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	paper_pdf "github.com/s4wave/spacewave/paper/pdf"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
)

// newTestPage returns a page whose picture is name.
func newTestPage(name string) *paper_pdf.Page {
	return &paper_pdf.Page{
		Info: &paper_scanner.Page{Width: 85, Height: 110, Resolution: 10, DataSize: uint64(len(name))}, JPEG: []byte(name),
	}
}

// TestPromptPages verifies that a person can scan, redo the last page and
// survive a failed scan without losing the pages before it.
func TestPromptPages(t *testing.T) {
	// Fail the third scan.
	results := []string{"one", "two", "", "two again", "three"}
	scan := func() ([]*paper_pdf.Page, error) {
		name := results[0]
		results = results[1:]
		if name == "" {
			return nil, errors.New("jam")
		}
		return []*paper_pdf.Page{newTestPage(name)}, nil
	}

	// Scan two pages, redo the second twice, ignore a typo and add a third.
	pages, err := promptPages(strings.NewReader("\n\nr\nr\nx\n\nq\n"), io.Discard, scan)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, page := range pages {
		got = append(got, string(page.JPEG))
	}
	if strings.Join(got, ",") != "one,two again,three" {
		t.Fatalf("pages = %q", got)
	}
}

// TestScanOutput verifies that scan keeps an existing document unless told to
// replace or extend it, and that an extended document keeps its pages.
func TestScanOutput(t *testing.T) {
	// Write a document of one page.
	name := filepath.Join(t.TempDir(), "signed.pdf")
	if err := writePDF(name, []*paper_pdf.Page{newTestPage("one")}); err != nil {
		t.Fatal(err)
	}
	if _, err := (&scanArgs{output: name}).openOutput(); err == nil {
		t.Fatal("scan would replace a document without --force")
	}

	// Add a page.
	pages, err := (&scanArgs{output: name, appendPages: true}).openOutput()
	if err != nil {
		t.Fatal(err)
	}
	if err := writePDF(name, append(pages, newTestPage("two"))); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	pages, err = paper_pdf.Read(data)
	if err != nil || len(pages) != 2 || !bytes.Equal(pages[0].JPEG, []byte("one")) {
		t.Fatalf("pages = %d, err = %v", len(pages), err)
	}
}

// TestParsePageRanges verifies the page lists print accepts.
func TestParsePageRanges(t *testing.T) {
	ranges, err := parsePageRanges("1-2, 5")
	if err != nil || len(ranges) != 2 || ranges[0].GetLast() != 2 || ranges[1].GetFirst() != 5 || ranges[1].GetLast() != 5 {
		t.Fatalf("ranges = %v, err = %v", ranges, err)
	}
	if _, err := parsePageRanges("1-"); err == nil {
		t.Fatal("accepted a range without an end")
	}
}
