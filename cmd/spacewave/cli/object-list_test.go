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

	"github.com/aperturerobotics/cli"
	"github.com/ghodss/yaml"
	"github.com/pkg/errors"
	space_world "github.com/s4wave/spacewave/core/space/world"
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
	// limits records each read's requested page size.
	limits []uint32
}

// ListObjects returns the next page, or the injected failure.
func (f *fakeLister) ListObjects(ctx context.Context, prefix, delimiter, startAfter string, limit uint32) ([]*world_types.ObjectMetadata, []string, bool, error) {
	// Run the hook, record the read and fail when asked.
	i := f.calls
	f.calls++
	f.starts = append(f.starts, startAfter)
	f.limits = append(f.limits, limit)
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
			if err := streamObjects(ctx, w, nil, l, "", format, nil, 0); err != nil {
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
			if err := streamObjects(context.Background(), &buf, nil, l, "", "text", nil, 0); err != nil {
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
	err := streamObjects(context.Background(), &buf, nil, &fakeLister{failAt: -1, pages: pages}, "", "text", roots, 0)
	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("streaming returned %v, want the root read failure", err)
	}
	if want := "KEY  TYPE  ROOT REF\na-0  t     2W1Mref\na-1  t\n"; buf.String() != want {
		t.Fatalf("output %q, want %q", buf.String(), want)
	}

	// Refuse JSON and YAML before reading a page.
	for _, format := range []string{"json", "yaml"} {
		l := &fakeLister{failAt: -1, pages: pages}
		if err := streamObjects(context.Background(), &buf, nil, l, "", format, roots, 0); err == nil || l.calls != 0 {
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
			if err := streamObjects(context.Background(), &buf, nil, &fakeLister{failAt: -1, pages: tt.pages}, "", "json", nil, 0); err != nil {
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
			err := streamObjects(context.Background(), &buf, nil, l, "", format, nil, 0)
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

// TestStreamWorldContentsLimit checks truncation, early stopping, stderr hint
// placement, and unlimited listing across text, JSON, and YAML formats.
func TestStreamWorldContentsLimit(t *testing.T) {
	// Verify truncation stops early and keeps JSON and YAML stdout valid.
	wantHint := "showing first 3 objects; pass --all to list all objects or --limit N / --prefix PREFIX to narrow\n"
	for _, format := range []string{"text", "json", "yaml"} {
		t.Run("truncate_"+format, func(t *testing.T) {
			// Serve three pages where the third must never be read.
			pages := [][]*world_types.ObjectMetadata{
				objPage("a", 2, "t"),
				objPage("b", 3, "u"),
				objPage("c", 5, "v"),
			}
			l := &fakeLister{failAt: -1, pages: pages}
			var out, errOut bytes.Buffer
			if err := streamObjects(t.Context(), &out, &errOut, l, "", format, nil, 3); err != nil {
				t.Fatal(err)
			}

			// Confirm early stop after seeing the 4th object and bounded page sizes.
			if l.calls != 2 {
				t.Fatalf("lister calls = %d, want 2 (stopped before third page)", l.calls)
			}
			if len(l.limits) != 2 || l.limits[0] != 4 || l.limits[1] != 2 {
				t.Fatalf("page limits = %v, want [4 2]", l.limits)
			}
			if errOut.String() != wantHint {
				t.Fatalf("stderr = %q, want %q", errOut.String(), wantHint)
			}

			// Verify stdout contains only the first 3 objects in valid format.
			switch format {
			case "text":
				want := "KEY  TYPE\na-0  t\na-1  t\nb-0  u\n"
				if out.String() != want {
					t.Fatalf("text stdout = %q, want %q", out.String(), want)
				}
			case "json":
				var wc space_world.WorldContents
				if err := wc.UnmarshalJSON(out.Bytes()); err != nil {
					t.Fatalf("invalid json stdout %q: %v", out.String(), err)
				}
				if len(wc.GetObjects()) != 3 || wc.GetObjects()[2].GetObjectKey() != "b-0" {
					t.Fatalf("json objects = %v, want 3 ending at b-0", wc.GetObjects())
				}
			case "yaml":
				jsonData, err := yaml.YAMLToJSON(out.Bytes())
				if err != nil {
					t.Fatalf("invalid yaml stdout %q: %v", out.String(), err)
				}
				var wc space_world.WorldContents
				if err := wc.UnmarshalJSON(jsonData); err != nil {
					t.Fatalf("unmarshal yaml->json %q: %v", string(jsonData), err)
				}
				if len(wc.GetObjects()) != 3 || wc.GetObjects()[2].GetObjectKey() != "b-0" {
					t.Fatalf("yaml objects = %v, want 3 ending at b-0", wc.GetObjects())
				}
			}
		})
	}

	// Verify exact-limit listings emit no hint, even when followed by type registrations.
	t.Run("exact_limit_with_trailing_types", func(t *testing.T) {
		pages := [][]*world_types.ObjectMetadata{
			objPage("a", 3, "t"),
			typePage("x"),
		}
		l := &fakeLister{failAt: -1, pages: pages}
		var out, errOut bytes.Buffer
		if err := streamObjects(t.Context(), &out, &errOut, l, "", "text", nil, 3); err != nil {
			t.Fatal(err)
		}
		if errOut.Len() != 0 {
			t.Fatalf("unexpected stderr hint %q", errOut.String())
		}
		if l.calls != 2 || l.limits[1] != 1 {
			t.Fatalf("calls=%d limits=%v, want 2 calls with lookahead limit 1", l.calls, l.limits)
		}
	})

	// Verify limit=0 (--all) lists every page without a truncation hint.
	t.Run("all_unlimited", func(t *testing.T) {
		pages := [][]*world_types.ObjectMetadata{
			objPage("a", 2, "t"),
			objPage("b", 2, "u"),
		}
		l := &fakeLister{failAt: -1, pages: pages}
		var out, errOut bytes.Buffer
		if err := streamObjects(t.Context(), &out, &errOut, l, "", "text", nil, 0); err != nil {
			t.Fatal(err)
		}
		if l.calls != 2 || errOut.Len() != 0 {
			t.Fatalf("calls=%d stderr=%q, want 2 calls and empty stderr", l.calls, errOut.String())
		}
		if !strings.Contains(out.String(), "b-1") {
			t.Fatalf("stdout %q missing last object", out.String())
		}
	})

	// Verify --root-refs only reads root refs for objects within the limit.
	t.Run("root_refs_stops_at_limit", func(t *testing.T) {
		var rootCalls []string
		roots := func(_ context.Context, key string) (string, error) {
			rootCalls = append(rootCalls, key)
			return "ref-" + key, nil
		}
		pages := [][]*world_types.ObjectMetadata{objPage("a", 5, "t")}
		l := &fakeLister{failAt: -1, pages: pages}
		var out, errOut bytes.Buffer
		if err := streamObjects(t.Context(), &out, &errOut, l, "", "text", roots, 2); err != nil {
			t.Fatal(err)
		}
		if len(rootCalls) != 2 || rootCalls[0] != "a-0" || rootCalls[1] != "a-1" {
			t.Fatalf("rootCalls = %v, want [a-0 a-1]", rootCalls)
		}
		if !strings.Contains(errOut.String(), "showing first 2 objects;") {
			t.Fatalf("stderr = %q, want truncation hint for 2", errOut.String())
		}
	})
}

// TestObjectListArgs checks positional [SPACE], --space, --limit, and --all
// flag parsing and validation on space objects list.
func TestObjectListArgs(t *testing.T) {
	// Verify valid argument and flag combinations through the real command tree.
	validCases := []struct {
		name      string
		args      []string
		wantSpace string
		wantLimit int
	}{
		{"default", []string{"objects", "list"}, "", defaultObjectListLimit},
		{"positional space", []string{"objects", "list", "skiffos"}, "skiffos", defaultObjectListLimit},
		{"flag space", []string{"objects", "--space", "skiffos", "list"}, "skiffos", defaultObjectListLimit},
		{"matching flag and positional", []string{"objects", "--space", "skiffos", "list", "skiffos"}, "skiffos", defaultObjectListLimit},
		{"custom limit", []string{"objects", "list", "--limit", "25", "skiffos"}, "skiffos", 25},
		{"zero limit", []string{"objects", "list", "--limit", "0"}, "", 0},
		{"all flag", []string{"objects", "list", "--all", "skiffos"}, "skiffos", 0},
	}
	for _, tt := range validCases {
		t.Run(tt.name, func(t *testing.T) {
			// Wire the object command with a probe action that invokes parseObjectListArgs.
			var statePath string
			var sessionIdx uint
			var spaceID string
			var gotSpace string
			var gotLimit int
			listCmd := buildObjectListCommand(&statePath, &sessionIdx, &spaceID)
			listCmd.Action = func(c *cli.Context) error {
				var err error
				gotSpace, gotLimit, err = parseObjectListArgs(c, spaceID)
				return err
			}
			objCmd := &cli.Command{
				Name:    "object",
				Aliases: []string{"objects"},
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:        "space-id",
						Aliases:     []string{"space"},
						Destination: &spaceID,
					},
				},
				Subcommands: []*cli.Command{listCmd},
			}

			// Run the CLI app with the test arguments.
			app := &cli.App{Name: "spacewave", Commands: []*cli.Command{objCmd}}
			if err := app.RunContext(t.Context(), append([]string{"spacewave"}, tt.args...)); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotSpace != tt.wantSpace || gotLimit != tt.wantLimit {
				t.Fatalf("got (space=%q, limit=%d), want (%q, %d)", gotSpace, gotLimit, tt.wantSpace, tt.wantLimit)
			}
		})
	}

	// Verify invalid argument and flag combinations fail before connecting to a daemon.
	errCases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			"conflicting flag and positional",
			[]string{"objects", "--space", "skiffos", "list", "other"},
			"pass the Space either with --space or as a positional argument, not both",
		},
		{
			"more than one positional space",
			[]string{"objects", "list", "skiffos", "extra"},
			"name at most one Space",
		},
		{
			"negative limit",
			[]string{"objects", "list", "--limit", "-1"},
			"--limit must be 0 or greater",
		},
	}
	for _, tt := range errCases {
		t.Run(tt.name, func(t *testing.T) {
			// Run the real newObjectCommand so validation runs before daemon connection.
			var statePath string
			var sessionIdx uint
			app := &cli.App{Name: "spacewave", Commands: []*cli.Command{newObjectCommand(&statePath, &sessionIdx)}}
			err := app.RunContext(t.Context(), append([]string{"spacewave"}, tt.args...))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}
