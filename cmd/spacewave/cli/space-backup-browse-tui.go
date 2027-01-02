//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pkg/errors"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_browse "github.com/s4wave/spacewave/core/space/backup/browse"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	"golang.org/x/term"
)

const (
	// browsePreviewMaxBytes caps interactive file previews at 256 KiB.
	browsePreviewMaxBytes = 256 << 10
	// browseModeObjects displays the root list of World objects.
	browseModeObjects = 0
	// browseModeUnixFSDir displays a UnixFS directory listing.
	browseModeUnixFSDir = 1
	// browseModeDetail displays a scrollable file preview or object summary.
	browseModeDetail = 2
)

// backupBrowseTUI holds the state of the interactive read-only backup browser.
type backupBrowseTUI struct {
	// mounted is the read-only mounted backup snapshot being browsed.
	mounted *space_backup_restore.MountedBackup
	// snapshotName is the short <seqno>-<ulid> name of the mounted snapshot.
	snapshotName string
	// seqno is the World sequence number of the mounted snapshot.
	seqno uint64
	// snapshotCount is the total number of snapshots in the backup.
	snapshotCount int

	// mode selects the active screen: objects, unixfs dir, or detail view.
	mode int
	// returnMode stores the mode to restore when leaving a detail view.
	returnMode int
	// objects holds all World objects in the mounted snapshot.
	objects []space_backup_browse.WorldObjectEntry
	// currentObj is the World object currently opened.
	currentObj space_backup_browse.WorldObjectEntry
	// dirParts holds the current directory path segments inside currentObj.
	dirParts []string
	// entries holds the current UnixFS directory entries.
	entries []space_backup_browse.UnixFSEntry
	// detailTitle is the breadcrumb label for the active detail view.
	detailTitle string
	// detailLines holds the pre-formatted lines of the active detail view.
	detailLines []string

	// cursor is the highlighted row index in list modes.
	cursor int
	// scroll is the top visible row index.
	scroll int
	// statusMsg holds an optional one-line status or error note in the footer.
	statusMsg string
}

// newBackupBrowseTUI constructs an interactive read-only browser for mounted.
func newBackupBrowseTUI(mounted *space_backup_restore.MountedBackup, snapshotCount int) *backupBrowseTUI {
	return &backupBrowseTUI{
		mounted:       mounted,
		snapshotName:  strings.TrimPrefix(mounted.IndexKey(), space_backup.IndexDir),
		seqno:         mounted.Seqno(),
		snapshotCount: snapshotCount,
		mode:          browseModeObjects,
	}
}

// LoadRoot populates the root World objects list from the mounted backup.
func (t *backupBrowseTUI) LoadRoot(ctx context.Context) error {
	// List all typed World objects and reset navigation state to the root view.
	objects, err := t.mounted.ListWorldObjects(ctx)
	if err != nil {
		return err
	}
	t.objects = objects
	t.mode = browseModeObjects
	t.cursor = 0
	t.scroll = 0
	t.statusMsg = ""
	return nil
}

// RunTerminal runs the alternate-screen raw-mode TUI loop until the user quits
// or ctx is cancelled.
func (t *backupBrowseTUI) RunTerminal(
	ctx context.Context,
	inFD, outFD int,
	in io.Reader,
	out io.Writer,
) error {
	// Enter raw mode and switch to the alternate screen; always restore on exit.
	oldState, err := term.MakeRaw(inFD)
	if err != nil {
		return errors.Wrap(err, "enable raw terminal mode")
	}
	defer func() {
		_, _ = io.WriteString(out, "\x1b[?25h\x1b[?1049l")
		_ = term.Restore(inFD, oldState)
	}()
	_, _ = io.WriteString(out, "\x1b[?1049h\x1b[?25l")

	// Start keyboard reader and terminal resize watcher.
	keys := make(chan []byte, 16)
	go func() {
		defer close(keys)
		buf := make([]byte, 32)
		for {
			n, readErr := in.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				keys <- chunk
			}
			if readErr != nil {
				return
			}
		}
	}()
	sigCh, stopResize := watchTerminalResize()
	defer stopResize()

	// Draw the initial frame and loop on input and resize events.
	redraw := func() {
		w, h, sizeErr := term.GetSize(outFD)
		if sizeErr != nil || w <= 0 || h <= 0 {
			w, h = 80, 24
		}
		_, _ = io.WriteString(out, t.Render(w, h))
	}
	redraw()

	// Process keyboard input, terminal resizes, and context cancellation until exit.
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sigCh:
			redraw()
		case seq, ok := <-keys:
			if !ok {
				return nil
			}
			_, h, _ := term.GetSize(outFD)
			pageStep := max(h-5, 1)
			if t.HandleKey(ctx, seq, pageStep) {
				return nil
			}
			redraw()
		}
	}
}

// HandleKey applies one raw terminal key sequence and returns true when the
// user requested to exit the browser.
func (t *backupBrowseTUI) HandleKey(ctx context.Context, seq []byte, pageStep int) bool {
	// Exit immediately on Ctrl+C or empty input.
	if len(seq) == 0 {
		return false
	}
	if len(seq) == 1 && seq[0] == 3 {
		return true
	}
	t.statusMsg = ""

	// Handle escape sequences (arrows, home, end, page up/down, Esc).
	if seq[0] == 0x1b {
		if len(seq) == 1 {
			t.goBack(ctx)
			return false
		}
		if len(seq) >= 3 && seq[1] == '[' {
			switch seq[2] {
			case 'A':
				t.moveSelection(-1)
			case 'B':
				t.moveSelection(1)
			case 'C':
				t.openSelected(ctx)
			case 'D':
				t.goBack(ctx)
			case 'H':
				t.moveTop()
			case 'F':
				t.moveBottom()
			case '5':
				t.moveSelection(-pageStep)
			case '6':
				t.moveSelection(pageStep)
			}
		}
		return false
	}

	// Handle single-byte navigation keys.
	switch seq[0] {
	case 'q', 'Q':
		if t.mode == browseModeDetail {
			t.goBack(ctx)
			return false
		}
		return true
	case 'j':
		t.moveSelection(1)
	case 'k':
		t.moveSelection(-1)
	case 'l', '\r', '\n':
		t.openSelected(ctx)
	case 'h', 0x7f, 0x08:
		t.goBack(ctx)
	case 'g':
		t.moveTop()
	case 'G':
		t.moveBottom()
	}
	return false
}

// Render builds a full-screen ANSI frame for the current browser state.
func (t *backupBrowseTUI) Render(cols, rows int) string {
	// Ensure minimum usable dimensions.
	if cols < 20 {
		cols = 20
	}
	if rows < 6 {
		rows = 6
	}
	bodyRows := max(rows-4, 1)

	// Build the entire frame in one buffer to avoid flicker.
	var sb strings.Builder
	sb.WriteString("\x1b[H")

	// Row 0: header bar showing snapshot name, seqno, and read-only badge.
	header := " spacewave backup mount (read-only) · " + t.snapshotName +
		" · seqno " + strconv.FormatUint(t.seqno, 10) +
		" (" + strconv.Itoa(t.snapshotCount) + " snapshots)"
	sb.WriteString("\x1b[1;30;46m")
	sb.WriteString(padOrTrim(header, cols))
	sb.WriteString("\x1b[0m\r\n")

	// Row 1: breadcrumb location bar.
	loc := t.locationLabel()
	pathBar := "--- " + loc + " "
	if len(pathBar) < cols {
		pathBar += strings.Repeat("-", cols-len(pathBar))
	}
	sb.WriteString("\x1b[90m")
	sb.WriteString(padOrTrim(pathBar, cols))
	sb.WriteString("\x1b[0m\r\n")

	// Body rows: object list, UnixFS directory listing, or detail viewer.
	switch t.mode {
	case browseModeObjects:
		t.renderObjectsBody(&sb, cols, bodyRows)
	case browseModeUnixFSDir:
		t.renderUnixFSDirBody(&sb, cols, bodyRows)
	case browseModeDetail:
		t.renderDetailBody(&sb, cols, bodyRows)
	}

	// Status line above footer.
	status := t.statusMsg
	if status == "" {
		status = t.defaultStatusLine()
	}
	sb.WriteString("\x1b[90m")
	sb.WriteString(padOrTrim(" "+status, cols))
	sb.WriteString("\x1b[0m\r\n")

	// Footer keybinding legend.
	footer := " ↑↓/jk: move · Enter/l: open · Backspace/Esc/h: back · g/G: top/bottom · q: quit"
	if t.mode == browseModeDetail {
		footer = " ↑↓/jk/PgUp/PgDn: scroll · g/G: top/bottom · Backspace/Esc/h/q: back"
	}
	sb.WriteString("\x1b[1;30;47m")
	sb.WriteString(padOrTrim(footer, cols))
	sb.WriteString("\x1b[0m")
	return sb.String()
}

// moveSelection moves the cursor (or scroll offset in detail mode) by delta.
func (t *backupBrowseTUI) moveSelection(delta int) {
	if t.mode == browseModeDetail {
		t.scroll = clampIndex(t.scroll+delta, len(t.detailLines))
		return
	}
	t.cursor = clampIndex(t.cursor+delta, t.activeListLen())
}

// moveTop jumps to the first item or top of the detail view.
func (t *backupBrowseTUI) moveTop() {
	t.cursor = 0
	t.scroll = 0
}

// moveBottom jumps to the last item or bottom of the detail view.
func (t *backupBrowseTUI) moveBottom() {
	if t.mode == browseModeDetail {
		t.scroll = max(len(t.detailLines)-1, 0)
		return
	}
	t.cursor = max(t.activeListLen()-1, 0)
}

// openSelected opens the currently highlighted object, directory, or file.
func (t *backupBrowseTUI) openSelected(ctx context.Context) {
	switch t.mode {
	case browseModeObjects:
		if t.cursor < 0 || t.cursor >= len(t.objects) {
			return
		}
		t.openWorldObject(ctx, t.objects[t.cursor])
	case browseModeUnixFSDir:
		if t.cursor < 0 || t.cursor >= len(t.entries) {
			return
		}
		t.openUnixFSEntry(ctx, t.entries[t.cursor])
	}
}

// openWorldObject enters a UnixFS object or displays metadata for Git, Secret,
// or other World objects.
func (t *backupBrowseTUI) openWorldObject(ctx context.Context, obj space_backup_browse.WorldObjectEntry) {
	switch obj.Kind {
	case space_backup_browse.ObjectKindUnixFS:
		entries, err := t.mounted.ListUnixFSDir(ctx, obj.Key, "")
		if err != nil {
			t.statusMsg = "error: " + err.Error()
			return
		}
		t.currentObj = obj
		t.dirParts = nil
		t.entries = entries
		t.mode = browseModeUnixFSDir
		t.cursor = 0
		t.scroll = 0

	case space_backup_browse.ObjectKindGitRepo:
		summary, err := t.mounted.InspectGitRepo(ctx, obj.Key)
		if err != nil {
			t.statusMsg = "error: " + err.Error()
			return
		}
		lines := []string{
			"Git repository: " + summary.ObjectKey,
			"HEAD: " + summary.Head,
			"",
			"References (" + strconv.Itoa(len(summary.Refs)) + "):",
		}
		for _, ref := range summary.Refs {
			lines = append(lines, "  "+ref.Name+"  "+ref.Target)
		}
		if len(summary.Refs) == 0 {
			lines = append(lines, "  (no refs)")
		}
		t.openDetail(browseModeObjects, obj.Key+" (git)", lines)

	case space_backup_browse.ObjectKindSecret:
		sec := t.mounted.InspectSecret(obj.Key)
		lines := []string{
			"Secret object: " + sec.ObjectKey,
			"Status:        " + secretStatusLabel(sec),
			"Payload bytes: " + strconv.Itoa(sec.PayloadBytes),
			"",
			"Secret values are intentionally hidden in read-only browse mode.",
		}
		t.openDetail(browseModeObjects, obj.Key+" (secret)", lines)

	default:
		lines := []string{
			"World object: " + obj.Key,
			"Types:        " + strings.Join(obj.Types, ", "),
		}
		t.openDetail(browseModeObjects, obj.Key, lines)
	}
}

// openUnixFSEntry descends into a subdirectory, previews a regular file, or
// shows symlink target details.
func (t *backupBrowseTUI) openUnixFSEntry(ctx context.Context, ent space_backup_browse.UnixFSEntry) {
	// Descend into subdirectories.
	if ent.IsDir {
		nextParts := append(append([]string(nil), t.dirParts...), ent.Name)
		entries, err := t.mounted.ListUnixFSDir(ctx, t.currentObj.Key, strings.Join(nextParts, "/"))
		if err != nil {
			t.statusMsg = "error: " + err.Error()
			return
		}
		t.dirParts = nextParts
		t.entries = entries
		t.cursor = 0
		t.scroll = 0
		return
	}

	// Show symlink target metadata without following symlinks outside the tree.
	relPath := path.Join(append(append([]string(nil), t.dirParts...), ent.Name)...)
	if ent.IsSymlink {
		lines := []string{
			"Symlink: " + path.Join(t.currentObj.Key, relPath),
			"Mode:    " + ent.Mode.String(),
			"Target:  " + ent.LinkTarget,
		}
		t.openDetail(browseModeUnixFSDir, path.Join(t.currentObj.Key, relPath), lines)
		return
	}

	// Preview regular file contents (text or hex dump for binary files).
	data, totalSize, truncated, err := t.mounted.ReadUnixFSFile(ctx, t.currentObj.Key, relPath, browsePreviewMaxBytes)
	if err != nil {
		t.statusMsg = "error: " + err.Error()
		return
	}
	title := path.Join(t.currentObj.Key, relPath) + " (" + formatBrowseSize(totalSize) + ")"
	t.openDetail(browseModeUnixFSDir, title, formatFilePreviewLines(data, totalSize, truncated))
}

// openDetail transitions into the scrollable detail viewer.
func (t *backupBrowseTUI) openDetail(returnMode int, title string, lines []string) {
	// Record the return screen and load the detail view content from the top.
	t.returnMode = returnMode
	t.detailTitle = title
	t.detailLines = lines
	t.mode = browseModeDetail
	t.scroll = 0
}

// goBack navigates up one level in the browser hierarchy.
func (t *backupBrowseTUI) goBack(ctx context.Context) {
	switch t.mode {
	case browseModeDetail:
		t.mode = t.returnMode
		t.scroll = 0
	case browseModeUnixFSDir:
		if len(t.dirParts) == 0 {
			t.mode = browseModeObjects
			t.cursor = 0
			t.scroll = 0
			return
		}
		prevParts := t.dirParts[:len(t.dirParts)-1]
		entries, err := t.mounted.ListUnixFSDir(ctx, t.currentObj.Key, strings.Join(prevParts, "/"))
		if err != nil {
			t.statusMsg = "error: " + err.Error()
			return
		}
		t.dirParts = prevParts
		t.entries = entries
		t.cursor = 0
		t.scroll = 0
	}
}

// renderObjectsBody renders the root World objects table into sb.
func (t *backupBrowseTUI) renderObjectsBody(sb *strings.Builder, cols, bodyRows int) {
	t.adjustScroll(bodyRows)
	for row := range bodyRows {
		idx := t.scroll + row
		if idx >= len(t.objects) {
			sb.WriteString(strings.Repeat(" ", cols))
			sb.WriteString("\r\n")
			continue
		}
		obj := t.objects[idx]
		line := " [" + padOrTrim(obj.Kind, 6) + "]  " + obj.Key
		if obj.Summary != "" {
			line += "   " + obj.Summary
		}
		writeBrowseRow(sb, line, cols, idx == t.cursor)
	}
}

// renderUnixFSDirBody renders the current UnixFS directory entries into sb.
func (t *backupBrowseTUI) renderUnixFSDirBody(sb *strings.Builder, cols, bodyRows int) {
	// Handle empty directories explicitly.
	t.adjustScroll(bodyRows)
	if len(t.entries) == 0 {
		writeBrowseRow(sb, " (empty directory)", cols, false)
		for range bodyRows - 1 {
			sb.WriteString(strings.Repeat(" ", cols))
			sb.WriteString("\r\n")
		}
		return
	}

	// Render each visible UnixFS entry with mode, size, and name.
	for row := range bodyRows {
		idx := t.scroll + row
		if idx >= len(t.entries) {
			sb.WriteString(strings.Repeat(" ", cols))
			sb.WriteString("\r\n")
			continue
		}
		ent := t.entries[idx]
		sizeStr := formatBrowseSize(ent.Size)
		if ent.IsDir {
			sizeStr = "-"
		}
		name := ent.Name
		if ent.IsDir {
			name += "/"
		} else if ent.IsSymlink && ent.LinkTarget != "" {
			name += " -> " + ent.LinkTarget
		}
		line := " " + padOrTrim(ent.Mode.String(), 10) + "  " + padLeft(sizeStr, 9) + "  " + name
		writeBrowseRow(sb, line, cols, idx == t.cursor)
	}
}

// renderDetailBody renders the scrollable detail lines into sb.
func (t *backupBrowseTUI) renderDetailBody(sb *strings.Builder, cols, bodyRows int) {
	maxScroll := max(len(t.detailLines)-bodyRows, 0)
	if t.scroll > maxScroll {
		t.scroll = maxScroll
	}
	for row := range bodyRows {
		idx := t.scroll + row
		if idx >= len(t.detailLines) {
			sb.WriteString(strings.Repeat(" ", cols))
			sb.WriteString("\r\n")
			continue
		}
		sb.WriteString(padOrTrim(" "+t.detailLines[idx], cols))
		sb.WriteString("\r\n")
	}
}

// adjustScroll keeps cursor within the visible viewport.
func (t *backupBrowseTUI) adjustScroll(bodyRows int) {
	if t.cursor < t.scroll {
		t.scroll = t.cursor
	}
	if t.cursor >= t.scroll+bodyRows {
		t.scroll = t.cursor - bodyRows + 1
	}
	if t.scroll < 0 {
		t.scroll = 0
	}
}

// activeListLen returns the item count for the active list mode.
func (t *backupBrowseTUI) activeListLen() int {
	switch t.mode {
	case browseModeObjects:
		return len(t.objects)
	case browseModeUnixFSDir:
		return len(t.entries)
	default:
		return len(t.detailLines)
	}
}

// locationLabel formats the breadcrumb bar for the active view.
func (t *backupBrowseTUI) locationLabel() string {
	switch t.mode {
	case browseModeObjects:
		return "/ (World objects)"
	case browseModeUnixFSDir:
		if len(t.dirParts) == 0 {
			return t.currentObj.Key + "/"
		}
		return t.currentObj.Key + "/" + strings.Join(t.dirParts, "/") + "/"
	default:
		return t.detailTitle
	}
}

// defaultStatusLine formats the summary count shown above the footer.
func (t *backupBrowseTUI) defaultStatusLine() string {
	switch t.mode {
	case browseModeObjects:
		return strconv.Itoa(len(t.objects)) + " World objects"
	case browseModeUnixFSDir:
		return strconv.Itoa(len(t.entries)) + " entries"
	default:
		return strconv.Itoa(len(t.detailLines)) + " lines"
	}
}

// writeBrowseRow writes one list row, inverted when selected.
func writeBrowseRow(sb *strings.Builder, text string, cols int, selected bool) {
	if selected {
		sb.WriteString("\x1b[7m")
		sb.WriteString(padOrTrim(text, cols))
		sb.WriteString("\x1b[0m\r\n")
		return
	}
	sb.WriteString(padOrTrim(text, cols))
	sb.WriteString("\r\n")
}

// clampIndex bounds idx into [0, length-1] (or 0 when length == 0).
func clampIndex(idx, length int) int {
	if length <= 0 || idx < 0 {
		return 0
	}
	if idx >= length {
		return length - 1
	}
	return idx
}

// padLeft right-aligns s to width with leading spaces.
func padLeft(s string, width int) string {
	if len(s) >= width {
		return s
	}
	return strings.Repeat(" ", width-len(s)) + s
}

// formatBrowseSize formats a byte count into a compact human-readable label.
func formatBrowseSize(n uint64) string {
	switch {
	case n >= 1<<30:
		return strconv.FormatUint(n/(1<<30), 10) + "." + strconv.FormatUint((n%(1<<30))*10/(1<<30), 10) + " GiB"
	case n >= 1<<20:
		return strconv.FormatUint(n/(1<<20), 10) + "." + strconv.FormatUint((n%(1<<20))*10/(1<<20), 10) + " MiB"
	case n >= 1<<10:
		return strconv.FormatUint(n/(1<<10), 10) + "." + strconv.FormatUint((n%(1<<10))*10/(1<<10), 10) + " KiB"
	default:
		return strconv.FormatUint(n, 10) + " B"
	}
}

// formatFilePreviewLines formats file bytes as numbered text lines or a hex
// dump when data appears to be binary.
func formatFilePreviewLines(data []byte, totalSize uint64, truncated bool) []string {
	// Handle empty files cleanly.
	if len(data) == 0 {
		return []string{"(empty file)"}
	}

	// Render a hex dump when the content contains NUL bytes or invalid UTF-8.
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		lines := []string{
			"Binary file (" + formatBrowseSize(totalSize) + ")",
			"",
		}
		dump := strings.TrimRight(hex.Dump(data[:min(len(data), 4096)]), "\n")
		lines = append(lines, strings.Split(dump, "\n")...)
		if uint64(min(len(data), 4096)) < totalSize {
			lines = append(lines, "", "... truncated; use --cat to stream full file ...")
		}
		return lines
	}

	// Render UTF-8 text lines with 1-based line numbers.
	rawLines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines)+2)
	for i, line := range rawLines {
		clean := strings.ReplaceAll(line, "\t", "    ")
		lines = append(lines, padLeft(strconv.Itoa(i+1), 4)+" | "+clean)
	}
	if truncated {
		lines = append(lines, "", "... truncated at "+formatBrowseSize(uint64(len(data)))+" of "+formatBrowseSize(totalSize)+"; use --cat for full file ...")
	}
	return lines
}
