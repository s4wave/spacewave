//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// fakeLister serves fixed pages of object metadata, one per call.
type fakeLister struct {
	// pages are the pages in order. The last reports no more.
	pages [][]*world_types.ObjectMetadata
	// failAt is the index of the page whose read fails, or -1.
	failAt int
	// before runs ahead of each page read with the page's index.
	before func(i int)
	// calls counts the reads.
	calls int
	// starts records each read's startAfter.
	starts []string
}

// ListObjects returns the next page, or the injected failure.
func (f *fakeLister) ListObjects(ctx context.Context, prefix, delimiter, startAfter string, limit uint32) ([]*world_types.ObjectMetadata, []string, bool, error) {
	// Run the hook, record the read and fail when asked.
	i := f.calls
	f.calls++
	f.starts = append(f.starts, startAfter)
	if f.before != nil {
		f.before(i)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, false, err
	}
	if i == f.failAt {
		return nil, nil, false, errors.New("boom")
	}
	if i >= len(f.pages) {
		return nil, nil, false, nil
	}
	return f.pages[i], nil, i < len(f.pages)-1, nil
}

// objPage builds a page of n objects named <name>-<i> of type typeID.
func objPage(name string, n int, typeID string) []*world_types.ObjectMetadata {
	page := make([]*world_types.ObjectMetadata, n)
	for i := range page {
		page[i] = &world_types.ObjectMetadata{ObjectKey: fmt.Sprintf("%s-%d", name, i), TypeID: typeID}
	}
	return page
}

// typePage builds a page holding one type registration.
func typePage(typeID string) []*world_types.ObjectMetadata {
	return []*world_types.ObjectMetadata{{ObjectKey: world_types.TypesPrefix + typeID}}
}

// signalWriter records writes and signals the first.
type signalWriter struct {
	mtx   sync.Mutex
	buf   bytes.Buffer
	first chan struct{}
}

// newSignalWriter returns an empty signalWriter.
func newSignalWriter() *signalWriter {
	return &signalWriter{first: make(chan struct{})}
}

// Write appends p and signals the first write.
func (w *signalWriter) Write(p []byte) (int, error) {
	// Signal the first write, then record it.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if w.buf.Len() == 0 && len(p) != 0 {
		close(w.first)
	}
	return w.buf.Write(p)
}

// String returns what was written.
func (w *signalWriter) String() string {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	return w.buf.String()
}

// TestStreamObjectsBeforeLastPage blocks the second page read until the first
// page's rows reach the writer, in each streaming format.
func TestStreamObjectsBeforeLastPage(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			// Gate the second read on the first page's output.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			w := newSignalWriter()
			var seen string
			l := &fakeLister{failAt: -1, pages: [][]*world_types.ObjectMetadata{objPage("a", 3, "t"), objPage("b", 2, "t")}}
			l.before = func(i int) {
				if i != 1 {
					return
				}
				select {
				case <-w.first:
					seen = w.String()
				case <-ctx.Done():
				}
			}

			// Stream both pages.
			if err := streamObjects(ctx, w, l, "", format, nil); err != nil {
				t.Fatal(err)
			}

			// The first page was on the writer before the second read, whole.
			if !strings.Contains(seen, "a-2") || strings.Contains(seen, "b-0") {
				t.Fatalf("output before the second page read = %q, want the first page alone", seen)
			}
			if l.calls != 2 || l.starts[1] != "a-2" {
				t.Fatalf("calls=%d starts=%v, want a second read after a-2", l.calls, l.starts)
			}
			if got := w.String(); !strings.Contains(got, "b-1") {
				t.Fatalf("final output lacks the second page: %q", got)
			}
		})
	}
}

// TestStreamObjectsTable checks the table output for each page layout.
func TestStreamObjectsTable(t *testing.T) {
	tests := []struct {
		name  string
		pages [][]*world_types.ObjectMetadata
		want  string
	}{
		{"empty", [][]*world_types.ObjectMetadata{nil}, "no objects\n"},
		{"only types", [][]*world_types.ObjectMetadata{typePage("x")}, "no objects\n"},
		{"single page", [][]*world_types.ObjectMetadata{objPage("a", 2, "t")}, "KEY  TYPE\na-0  t\na-1  t\n"},
		{
			"multi page keeps order with one header",
			[][]*world_types.ObjectMetadata{objPage("a", 2, "t"), typePage("x"), objPage("b", 2, "u")},
			"KEY  TYPE\na-0  t\na-1  t\nb-0  u\nb-1  u\n",
		},
		{
			"each page aligns itself",
			[][]*world_types.ObjectMetadata{objPage("a", 1, "t"), objPage("longer", 1, "u")},
			"KEY  TYPE\na-0  t\nlonger-0  u\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Stream the pages as a table.
			var buf bytes.Buffer
			l := &fakeLister{failAt: -1, pages: tt.pages}
			if err := streamObjects(context.Background(), &buf, l, "", "text", nil); err != nil {
				t.Fatal(err)
			}

			// Compare it with the expected rows.
			if buf.String() != tt.want {
				t.Fatalf("output %q, want %q", buf.String(), tt.want)
			}
		})
	}
}

// TestStreamObjectsRootRefs adds each object's root ref as a third column,
// stops at the first failed read, and refuses the formats without the column.
func TestStreamObjectsRootRefs(t *testing.T) {
	// Name a root for a-0 only and fail the read of b-0.
	roots := func(_ context.Context, key string) (string, error) {
		switch key {
		case "a-0":
			return "2W1Mref", nil
		case "b-0":
			return "", errors.New("gone")
		}
		return "", nil
	}
	pages := [][]*world_types.ObjectMetadata{objPage("a", 2, "t"), typePage("x"), objPage("b", 1, "u")}

	// Stream the table and stop at the failed read after the first page.
	var buf bytes.Buffer
	err := streamObjects(context.Background(), &buf, &fakeLister{failAt: -1, pages: pages}, "", "text", roots)
	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("streaming returned %v, want the root read failure", err)
	}
	if want := "KEY  TYPE  ROOT REF\na-0  t     2W1Mref\na-1  t\n"; buf.String() != want {
		t.Fatalf("output %q, want %q", buf.String(), want)
	}

	// Refuse JSON and YAML before reading a page.
	for _, format := range []string{"json", "yaml"} {
		l := &fakeLister{failAt: -1, pages: pages}
		if err := streamObjects(context.Background(), &buf, l, "", format, roots); err == nil || l.calls != 0 {
			t.Fatalf("%s with root refs returned %v after %d reads, want a refusal before any", format, err, l.calls)
		}
	}
}

// TestStreamObjectsJSON checks that the streamed document is byte for byte the
// one the collected listing marshals, for each page layout.
func TestStreamObjectsJSON(t *testing.T) {
	tests := []struct {
		name  string
		pages [][]*world_types.ObjectMetadata
	}{
		{"empty", [][]*world_types.ObjectMetadata{nil}},
		{"only types", [][]*world_types.ObjectMetadata{typePage("x"), typePage("y")}},
		{"single page", [][]*world_types.ObjectMetadata{objPage("a", 2, "t")}},
		{"multi page", [][]*world_types.ObjectMetadata{objPage("a", 2, "t"), objPage("b", 3, "u"), objPage("c", 1, "")}},
		{"objects and types", [][]*world_types.ObjectMetadata{objPage("a", 2, "t"), typePage("x"), objPage("b", 1, "u"), typePage("y")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Marshal the whole listing, as one document.
			wc, err := collectWorldContents(context.Background(), &fakeLister{failAt: -1, pages: tt.pages}, "")
			if err != nil {
				t.Fatal(err)
			}
			want, err := wc.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}

			// Stream the same pages.
			var buf bytes.Buffer
			if err := streamObjects(context.Background(), &buf, &fakeLister{failAt: -1, pages: tt.pages}, "", "json", nil); err != nil {
				t.Fatal(err)
			}
			if buf.String() != string(want)+"\n" {
				t.Fatalf("streamed %q, want %q", buf.String(), string(want)+"\n")
			}
		})
	}
}

// TestStreamObjectsPageError checks that a failed second page keeps the first
// page's output and returns the error.
func TestStreamObjectsPageError(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			// Stream pages whose second read fails.
			var buf bytes.Buffer
			l := &fakeLister{failAt: 1, pages: [][]*world_types.ObjectMetadata{objPage("a", 2, "t"), objPage("b", 2, "t")}}
			err := streamObjects(context.Background(), &buf, l, "", format, nil)
			if err == nil || !strings.Contains(err.Error(), "list objects: boom") {
				t.Fatalf("error %v, want list objects: boom", err)
			}

			// Keep the first page and leave a JSON document unfinished.
			got := buf.String()
			if !strings.Contains(got, "a-1") || strings.Contains(got, "b-0") || strings.Contains(got, "no objects") {
				t.Fatalf("output %q, want the first page alone", got)
			}
			if format == "json" && strings.HasSuffix(got, "\n") {
				t.Fatalf("a failed listing finished its JSON document: %q", got)
			}
		})
	}
}

// TestCollectWorldContentsPages checks the collected listing, which device
// lookups use, spans every page with the types split out.
func TestCollectWorldContentsPages(t *testing.T) {
	l := &fakeLister{failAt: -1, pages: [][]*world_types.ObjectMetadata{objPage("a", 2, "t"), typePage("x"), objPage("b", 1, "u")}}
	wc, err := collectWorldContents(context.Background(), l, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(wc.GetObjects()) != 3 || len(wc.GetObjectTypes()) != 1 || wc.GetObjects()[2].GetObjectKey() != "b-0" {
		t.Fatalf("collected %d objects and %d types", len(wc.GetObjects()), len(wc.GetObjectTypes()))
	}
}
