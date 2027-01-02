package bldr_frontend

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

// reloadMergeWindow bounds how long ReloadReporter waits for multiple attached
// pages to report the same session sequence before printing one merged line.
const reloadMergeWindow = 50 * time.Millisecond

// FormatReloadRung returns the short rung label used in terminal output.
func FormatReloadRung(rung ReloadRung) string {
	switch rung {
	case ReloadRung_RELOAD_RUNG_F0:
		return "F0"
	case ReloadRung_RELOAD_RUNG_F1:
		return "F1"
	case ReloadRung_RELOAD_RUNG_F2:
		return "F2"
	case ReloadRung_RELOAD_RUNG_F3:
		return "F3"
	case ReloadRung_RELOAD_RUNG_F4:
		return "F4"
	case ReloadRung_RELOAD_RUNG_B1:
		return "B1"
	case ReloadRung_RELOAD_RUNG_B2:
		return "B2"
	case ReloadRung_RELOAD_RUNG_P1:
		return "P1"
	case ReloadRung_RELOAD_RUNG_P2:
		return "P2"
	case ReloadRung_RELOAD_RUNG_ERROR:
		return "ERROR"
	case ReloadRung_RELOAD_RUNG_ENTRYPOINT_UPDATE:
		return "ENTRYPOINT_UPDATE"
	default:
		return "UNKNOWN"
	}
}

// RungSeverity orders reload rungs so merged reports retain the widest unit
// replaced across attached pages.
func RungSeverity(rung ReloadRung) int {
	switch rung {
	case ReloadRung_RELOAD_RUNG_F0:
		return 1
	case ReloadRung_RELOAD_RUNG_F1:
		return 2
	case ReloadRung_RELOAD_RUNG_F2:
		return 3
	case ReloadRung_RELOAD_RUNG_F3:
		return 4
	case ReloadRung_RELOAD_RUNG_F4:
		return 5
	case ReloadRung_RELOAD_RUNG_B1:
		return 6
	case ReloadRung_RELOAD_RUNG_B2:
		return 7
	case ReloadRung_RELOAD_RUNG_P1:
		return 8
	case ReloadRung_RELOAD_RUNG_P2:
		return 9
	case ReloadRung_RELOAD_RUNG_ENTRYPOINT_UPDATE:
		return 10
	case ReloadRung_RELOAD_RUNG_ERROR:
		return 11
	default:
		return 0
	}
}

// FormatReloadEvent renders one terminal line for a reload event and optional
// merged page count.
func FormatReloadEvent(event *ReloadEvent, pageCount int) string {
	// Lead with the rung label and the saved file or replaced targets.
	parts := []string{"[reload]", FormatReloadRung(event.GetRung())}
	if saved := event.GetSavedFile(); saved != "" {
		parts = append(parts, saved)
	} else if replaced := event.GetReplaced(); len(replaced) > 0 {
		parts = append(parts, strings.Join(replaced, ", "))
	}

	// Append cause, elapsed duration, and merged page count when present.
	var details []string
	if cause := event.GetCause(); cause != "" {
		details = append(details, cause)
	}
	if ms := event.GetDurationMs(); ms > 0 {
		details = append(details, fmt.Sprintf("%dms", ms))
	}
	if pageCount > 1 {
		details = append(details, fmt.Sprintf("%d pages", pageCount))
	}
	if len(details) > 0 {
		parts = append(parts, fmt.Sprintf("(%s)", strings.Join(details, ", ")))
	}
	return strings.Join(parts, " ")
}

// reloadMergeKey groups page reports that belong to one compiler update.
type reloadMergeKey struct {
	sessionID string
	sequence  uint64
}

// pendingReloadBatch accumulates reports from multiple pages for one update.
type pendingReloadBatch struct {
	event    *ReloadEvent
	pages    int
	expected int
	timer    *time.Timer
}

// ReloadReporter prints one terminal line per reload event, merging reports
// from multiple attached pages that share a compiler session and sequence.
type ReloadReporter struct {
	le          *logrus.Entry
	mergeWindow time.Duration
	onEmit      func(event *ReloadEvent, pageCount int, line string)

	mu      sync.Mutex
	pending map[reloadMergeKey]*pendingReloadBatch
}

// NewReloadReporter constructs a ReloadReporter that logs to le.
func NewReloadReporter(le *logrus.Entry) *ReloadReporter {
	return &ReloadReporter{
		le:          le,
		mergeWindow: reloadMergeWindow,
		pending:     make(map[reloadMergeKey]*pendingReloadBatch),
	}
}

// Report records one ReloadEvent and prints immediately when only one page is
// attached or when the event is not tied to a compiler sequence.
func (r *ReloadReporter) Report(event *ReloadEvent, attachedPages int) {
	// Ignore nil events from callers with nothing to report.
	if event == nil {
		return
	}

	// Print immediately when no multi-page merge is possible.
	if attachedPages <= 1 || event.GetSessionId() == "" || event.GetSequence() == 0 {
		r.emit(event.CloneVT(), 1)
		return
	}

	// Merge reports that share a session and sequence across attached pages.
	key := reloadMergeKey{
		sessionID: event.GetSessionId(),
		sequence:  event.GetSequence(),
	}
	var flushEvent *ReloadEvent
	var flushPages int
	r.mu.Lock()
	batch, ok := r.pending[key]
	if !ok {
		batch = &pendingReloadBatch{
			event:    event.CloneVT(),
			pages:    1,
			expected: attachedPages,
		}
		batch.timer = time.AfterFunc(r.mergeWindow, func() {
			r.flush(key, batch)
		})
		r.pending[key] = batch
	} else {
		batch.pages++
		mergeReloadEvent(batch.event, event)
		if batch.pages >= batch.expected {
			batch.timer.Stop()
			delete(r.pending, key)
			flushEvent = batch.event
			flushPages = batch.pages
		}
	}
	r.mu.Unlock()

	// Emit the merged batch outside the lock once every attached page reported.
	if flushEvent != nil {
		r.emit(flushEvent, flushPages)
	}
}

// Close flushes all pending merged batches before shutdown.
func (r *ReloadReporter) Close() {
	// Drain every pending batch under the lock before emitting outside it.
	r.mu.Lock()
	batches := make([]*pendingReloadBatch, 0, len(r.pending))
	for key, batch := range r.pending {
		batch.timer.Stop()
		batches = append(batches, batch)
		delete(r.pending, key)
	}
	r.mu.Unlock()

	// Emit each drained batch in turn.
	for _, batch := range batches {
		r.emit(batch.event, batch.pages)
	}
}

// flush emits one timed-out batch if that exact batch is still pending.
func (r *ReloadReporter) flush(key reloadMergeKey, expected *pendingReloadBatch) {
	// Remove the pending batch under the lock only when it matches expected,
	// so a late timer from an earlier batch cannot evict a replacement batch.
	r.mu.Lock()
	batch, ok := r.pending[key]
	if ok && batch == expected {
		delete(r.pending, key)
	} else {
		ok = false
	}
	r.mu.Unlock()

	// Emit the timed-out batch outside the lock.
	if ok {
		r.emit(batch.event, batch.pages)
	}
}

// emit formats and logs one completed reload event.
func (r *ReloadReporter) emit(event *ReloadEvent, pageCount int) {
	line := FormatReloadEvent(event, pageCount)
	if r.onEmit != nil {
		r.onEmit(event, pageCount, line)
	}
	if r.le == nil {
		return
	}
	if event.GetRung() == ReloadRung_RELOAD_RUNG_ERROR || event.GetRung() == ReloadRung_RELOAD_RUNG_F4 {
		r.le.Warn(line)
	} else {
		r.le.Info(line)
	}
}

// mergeReloadEvent folds incoming into target, retaining the widest rung, the
// longest duration, and the union of replaced targets.
func mergeReloadEvent(target, incoming *ReloadEvent) {
	// Keep the widest rung and its cause.
	if RungSeverity(incoming.GetRung()) > RungSeverity(target.GetRung()) {
		target.Rung = incoming.GetRung()
		if incoming.GetCause() != "" {
			target.Cause = incoming.GetCause()
		}
	} else if target.GetCause() == "" && incoming.GetCause() != "" {
		target.Cause = incoming.GetCause()
	}

	// Preserve saved file, maximum elapsed time, and deduplicated targets.
	if target.GetSavedFile() == "" && incoming.GetSavedFile() != "" {
		target.SavedFile = incoming.GetSavedFile()
	}
	if incoming.GetDurationMs() > target.GetDurationMs() {
		target.DurationMs = incoming.GetDurationMs()
	}
	seen := make(map[string]struct{}, len(target.Replaced))
	for _, rep := range target.Replaced {
		seen[rep] = struct{}{}
	}
	for _, rep := range incoming.GetReplaced() {
		if _, ok := seen[rep]; !ok {
			seen[rep] = struct{}{}
			target.Replaced = append(target.Replaced, rep)
		}
	}
}
