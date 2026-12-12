package bldr_frontend

import (
	"testing"
	"time"
)

// TestReloadReporterFormatsSinglePage verifies single-page formatting and immediate emission.
func TestReloadReporterFormatsSinglePage(t *testing.T) {
	// Capture emitted lines from a reporter configured with no logger.
	reporter := NewReloadReporter(nil)
	var lines []string
	reporter.onEmit = func(_ *ReloadEvent, _ int, line string) {
		lines = append(lines, line)
	}

	// Report one F1 update and one F4 document reload.
	reporter.Report(&ReloadEvent{
		Rung:       ReloadRung_RELOAD_RUNG_F1,
		SavedFile:  "app/Foo.tsx",
		DurationMs: 18,
		SessionId:  "s1",
		Sequence:   3,
	}, 1)
	reporter.Report(&ReloadEvent{
		Rung:      ReloadRung_RELOAD_RUNG_F4,
		SavedFile: "app/App.tsx",
		Cause:     "unaccepted update",
		SessionId: "s1",
		Sequence:  4,
	}, 1)

	// Verify both lines match the expected single-line format.
	if len(lines) != 2 {
		t.Fatalf("expected 2 emitted lines, got %d", len(lines))
	}
	if lines[0] != "[reload] F1 app/Foo.tsx (18ms)" {
		t.Fatalf("unexpected F1 line: %q", lines[0])
	}
	if lines[1] != "[reload] F4 app/App.tsx (unaccepted update)" {
		t.Fatalf("unexpected F4 line: %q", lines[1])
	}
}

// TestReloadReporterMergesMultiplePages verifies that reports for one update
// across multiple attached pages merge into one line with the widest rung.
func TestReloadReporterMergesMultiplePages(t *testing.T) {
	// Capture merged output with a short merge window.
	reporter := NewReloadReporter(nil)
	reporter.mergeWindow = 20 * time.Millisecond
	var gotLines []string
	var gotPages []int
	var gotRungs []ReloadRung
	reporter.onEmit = func(ev *ReloadEvent, pages int, line string) {
		gotLines = append(gotLines, line)
		gotPages = append(gotPages, pages)
		gotRungs = append(gotRungs, ev.GetRung())
	}

	// Report F1 from the first page and F2 from the second page for sequence 7.
	reporter.Report(&ReloadEvent{
		Rung:       ReloadRung_RELOAD_RUNG_F1,
		SavedFile:  "app/View.tsx",
		Replaced:   []string{"/app/View.tsx"},
		DurationMs: 12,
		SessionId:  "s1",
		Sequence:   7,
	}, 2)
	if len(gotLines) != 0 {
		t.Fatalf("expected report to wait for second page, got %v", gotLines)
	}
	reporter.Report(&ReloadEvent{
		Rung:       ReloadRung_RELOAD_RUNG_F2,
		SavedFile:  "app/View.tsx",
		Cause:      "unaccepted update",
		Replaced:   []string{"/@bldr-view/app/View.tsx"},
		DurationMs: 25,
		SessionId:  "s1",
		Sequence:   7,
	}, 2)

	// Verify one merged line with F2, max duration, and page count 2.
	if len(gotLines) != 1 {
		t.Fatalf("expected 1 merged line, got %d", len(gotLines))
	}
	if gotRungs[0] != ReloadRung_RELOAD_RUNG_F2 {
		t.Fatalf("expected widest rung F2, got %v", gotRungs[0])
	}
	if gotPages[0] != 2 {
		t.Fatalf("expected 2 pages, got %d", gotPages[0])
	}
	want := "[reload] F2 app/View.tsx (unaccepted update, 25ms, 2 pages)"
	if gotLines[0] != want {
		t.Fatalf("got %q, want %q", gotLines[0], want)
	}
}
