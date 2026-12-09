//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/unixfs/ncdu"
	"golang.org/x/term"
)

// buildFsNcduCommand builds the interactive ncdu-style UnixFS explorer and TUI
// ObjectViewer for UnixFS objects.
func buildFsNcduCommand() *cli.Command {
	// Configure shared fs flags and launch the interactive ncdu explorer.
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:      "ncdu",
		Aliases:   []string{"du", "browse", "view"},
		Usage:     "interactive ncdu-style disk usage explorer and TUI viewer for UnixFS",
		ArgsUsage: "[uri]",
		Description: fsURIDescription(
			"Open an interactive ncdu-style terminal explorer for a UnixFS object, "+
				"showing recursive directory sizes, usage bars, sorting, metadata, and deletion. "+
				"Defaults to the 'files' object when no URI is given.",
			`  # explore the default files object in a space
  spacewave fs ncdu --session-index 3 --space r2-test

  # explore a specific UnixFS object or subdirectory
  spacewave fs ncdu --space r2-test files/-/assets`,
		),
		Flags: commonFsFlags(&statePath, &spaceID, &sessIdx),
		Action: func(c *cli.Context) error {
			// Default to the "files" object when no URI argument is provided.
			uriArg := "files"
			if c.NArg() > 0 {
				uriArg = c.Args().First()
			}
			uri, err := parseFsURI(uriArg, spaceID, sessIdx)
			if err != nil {
				return err
			}

			// Require a terminal for interactive TUI rendering.
			fd := int(os.Stdin.Fd())
			outFd := int(os.Stdout.Fd())
			if !term.IsTerminal(fd) || !term.IsTerminal(outFd) {
				return errors.New("fs ncdu requires an interactive terminal")
			}

			// Mount the UnixFS object and start the ncdu explorer.
			fc, cleanup, err := mountFsContext(c, statePath, uri)
			if err != nil {
				return err
			}
			defer cleanup()

			// Build the window title and run the interactive ncdu TUI.
			title := uri.objectKey
			if uri.spaceID != "" {
				title = uri.spaceID + "/" + uri.objectKey
			}
			reader := ncdu.NewRPCReader(fc.fsSvc, fc.resClient)
			return runNcduTUI(c.Context, title, uri.path, reader)
		},
	}
}

// runNcduTUI runs the alternate-screen ncdu terminal event loop until the user
// quits or ctx is cancelled.
func runNcduTUI(ctx context.Context, title, rootPath string, reader ncdu.DirReader) error {
	// Put stdin into raw mode and enter the terminal alternate screen.
	inFd := int(os.Stdin.Fd())
	outFd := int(os.Stdout.Fd())
	oldState, err := term.MakeRaw(inFd)
	if err != nil {
		return errors.Wrap(err, "enable raw terminal mode")
	}
	defer func() {
		_, _ = os.Stdout.WriteString("\x1b[?25h\x1b[?1049l")
		_ = term.Restore(inFd, oldState)
	}()
	_, _ = os.Stdout.WriteString("\x1b[?1049h\x1b[?25l")

	// Start the ncdu model and background tree scan.
	updates := make(chan struct{}, 1)
	notify := func() {
		select {
		case updates <- struct{}{}:
		default:
		}
	}
	model := ncdu.NewModel(ctx, title, rootPath, reader, notify)
	defer model.Close()
	model.StartScan()

	// Listen for keyboard input and terminal resize signals.
	keys := make(chan []byte, 16)
	go readNcduInput(keys)
	sigCh, stopResize := watchTerminalResize()
	defer stopResize()

	// Render immediately and loop on input, scan updates, and resizes.
	scroll := 0
	redraw := func() {
		w, h, sizeErr := term.GetSize(outFd)
		if sizeErr != nil || w <= 0 || h <= 0 {
			w, h = 80, 24
		}
		snap := model.Snapshot()
		scroll = renderNcduFrame(os.Stdout, snap, w, h, scroll)
	}
	redraw()

	// Loop until quit, cancellation, or EOF while handling scan updates and resizes.
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-updates:
			redraw()
		case <-sigCh:
			redraw()
		case seq, ok := <-keys:
			if !ok {
				return nil
			}
			_, h, _ := term.GetSize(outFd)
			pageStep := max(h-5, 1)
			if handleNcduKey(ctx, model, seq, pageStep) {
				return nil
			}
			redraw()
		}
	}
}

// readNcduInput reads raw key chunks from stdin until EOF or read error.
func readNcduInput(keys chan<- []byte) {
	// Forward each read chunk as a copied slice to the event loop.
	defer close(keys)
	buf := make([]byte, 32)
	for {
		n, err := os.Stdin.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			keys <- chunk
		}
		if err != nil {
			return
		}
	}
}

// handleNcduKey dispatches one raw terminal key sequence against model and
// returns true when the user requested exit.
func handleNcduKey(ctx context.Context, model *ncdu.Model, seq []byte, pageStep int) bool {
	// Handle Ctrl+C immediately from any state.
	if len(seq) == 1 && seq[0] == 3 {
		return true
	}

	// Route modal overlay keys before normal browsing keys.
	snap := model.Snapshot()
	switch snap.State {
	case ncdu.StateConfirmDelete:
		if len(seq) == 1 && (seq[0] == 'y' || seq[0] == 'Y') {
			go model.ConfirmDelete(ctx)
			return false
		}
		model.CancelOverlay()
		return false
	case ncdu.StateInfo, ncdu.StateHelp:
		if len(seq) == 1 && seq[0] == 'q' {
			return true
		}
		model.CancelOverlay()
		return false
	}

	// Handle escape sequences (arrows, page up/down, home/end, Esc).
	if seq[0] == 0x1b {
		if len(seq) == 1 {
			model.GoUp()
			return false
		}
		if len(seq) >= 3 && seq[1] == '[' {
			switch seq[2] {
			case 'A':
				model.MoveUp()
			case 'B':
				model.MoveDown()
			case 'C':
				model.Enter()
			case 'D':
				model.GoUp()
			case 'H':
				model.MoveTop()
			case 'F':
				model.MoveBottom()
			case '5':
				model.PageUp(pageStep)
			case '6':
				model.PageDown(pageStep)
			}
		}
		return false
	}

	// Handle single-byte ncdu navigation, sort, display, and mutation keys.
	switch seq[0] {
	case 'q', 'Q':
		return true
	case 'j':
		model.MoveDown()
	case 'k':
		model.MoveUp()
	case 'l', '\r', '\n':
		model.Enter()
	case 'h', 0x7f, 0x08:
		model.GoUp()
	case 'g':
		model.MoveTop()
	case 'G':
		model.MoveBottom()
	case 's':
		model.SetSort(ncdu.SortSize)
	case 'n':
		model.SetSort(ncdu.SortName)
	case 'C':
		model.SetSort(ncdu.SortItems)
	case 'M':
		model.SetSort(ncdu.SortMtime)
	case 'b':
		model.CycleGraph()
	case 'i':
		model.ToggleInfo()
	case 'd':
		model.RequestDelete()
	case 'r':
		model.StartScan()
	case '?':
		model.ToggleHelp()
	}
	return false
}

// renderNcduFrame writes a full-screen ANSI frame for snap and returns the
// updated top scroll offset.
func renderNcduFrame(w *os.File, snap ncdu.Snapshot, cols, rows, scroll int) int {
	// Keep the cursor within the visible body viewport.
	bodyRows := max(rows-4, 1)
	if snap.Cursor < scroll {
		scroll = snap.Cursor
	}
	if snap.Cursor >= scroll+bodyRows {
		scroll = snap.Cursor - bodyRows + 1
	}
	if scroll < 0 {
		scroll = 0
	}

	// Build the entire frame in one buffer to avoid flicker.
	var sb strings.Builder
	sb.WriteString("\x1b[H")

	// Row 0: header bar with object title, sort badge, and scan indicator.
	dirArrow := "↓"
	if snap.SortAsc {
		dirArrow = "↑"
	}
	header := fmt.Sprintf(" spacewave ncdu · %s   [sort: %s%s]", snap.Title, snap.SortKey.Label(), dirArrow)
	if snap.Stats.Scanning {
		header += fmt.Sprintf("   scanning (%d dirs)...", snap.Stats.DirsScanned)
	}
	sb.WriteString("\x1b[1;30;46m")
	sb.WriteString(padOrTrim(header, cols))
	sb.WriteString("\x1b[0m\r\n")

	// Row 1: path separator line.
	pathBar := "--- " + snap.CurrentPath + " "
	if len(pathBar) < cols {
		pathBar += strings.Repeat("-", cols-len(pathBar))
	}
	sb.WriteString("\x1b[90m")
	sb.WriteString(padOrTrim(pathBar, cols))
	sb.WriteString("\x1b[0m\r\n")

	// Body rows: directory listing or active modal overlay.
	switch snap.State {
	case ncdu.StateInfo:
		renderNcduOverlay(&sb, "Entry Info (press any key to close)", ncdu.InfoLines(snap.SelectedNode), cols, bodyRows)
	case ncdu.StateHelp:
		renderNcduOverlay(&sb, "Keyboard Shortcuts (press any key to close)", ncdu.HelpLines(), cols, bodyRows)
	case ncdu.StateConfirmDelete:
		targetPath := ""
		targetSize := ""
		if snap.PendingDelete != nil {
			targetPath = "/" + snap.PendingDelete.Path
			targetSize = ncdu.FormatSize(snap.PendingDelete.TotalSize)
		}
		lines := []string{
			fmt.Sprintf("Delete %s (%s)?", targetPath, targetSize),
			"",
			"Press 'y' to permanently delete from this UnixFS object, or any other key to cancel.",
		}
		renderNcduOverlay(&sb, "Confirm Delete", lines, cols, bodyRows)
	default:
		renderNcduRows(&sb, snap, cols, bodyRows, scroll)
	}

	// Summary bar (row H-2).
	summary := fmt.Sprintf(" Total usage: %s   Items: %d", ncdu.FormatSize(snap.DirTotalBytes), snap.DirTotalItems)
	if snap.Notice != "" {
		summary += "   · " + snap.Notice
	} else if snap.Stats.Errors > 0 {
		summary += fmt.Sprintf("   · %d scan errors", snap.Stats.Errors)
	}
	sb.WriteString("\x1b[30;47m")
	sb.WriteString(padOrTrim(summary, cols))
	sb.WriteString("\x1b[0m\r\n")

	// Footer key hints (row H-1).
	footer := " ↑/↓ move · Enter open · ←/h up · s/n/C/M sort · b graph · i info · d del · r rescan · ? help · q quit"
	sb.WriteString("\x1b[90m")
	sb.WriteString(padOrTrim(footer, cols))
	sb.WriteString("\x1b[0m")

	// Flush the assembled ANSI frame to the terminal in one write.
	_, _ = w.WriteString(sb.String())
	return scroll
}

// renderNcduRows formats the visible directory rows into sb.
func renderNcduRows(sb *strings.Builder, snap ncdu.Snapshot, cols, bodyRows, scroll int) {
	// Render empty-state message when the directory has no entries yet.
	if len(snap.Rows) == 0 {
		msg := " (empty directory)"
		if snap.Stats.Scanning {
			msg = " Scanning..."
		}
		sb.WriteString("\x1b[90m")
		sb.WriteString(padOrTrim(msg, cols))
		sb.WriteString("\x1b[0m\r\n")
		for r := 1; r < bodyRows; r++ {
			sb.WriteString(strings.Repeat(" ", cols))
			sb.WriteString("\r\n")
		}
		return
	}

	// Render each visible row with size, optional bar/percent, and colored name.
	for r := 0; r < bodyRows; r++ {
		idx := scroll + r
		if idx >= len(snap.Rows) {
			sb.WriteString(strings.Repeat(" ", cols))
			sb.WriteString("\r\n")
			continue
		}
		row := snap.Rows[idx]
		line := formatNcduRowLine(row, snap.GraphMode, cols)
		switch {
		case row.Selected:
			sb.WriteString("\x1b[1;30;47m")
		case row.Flag == '!':
			sb.WriteString("\x1b[31m")
		case row.Node != nil && row.Node.IsDir:
			sb.WriteString("\x1b[1;36m")
		case row.Node != nil && row.Node.IsSymlink:
			sb.WriteString("\x1b[35m")
		default:
			sb.WriteString("\x1b[0m")
		}
		sb.WriteString(line)
		sb.WriteString("\x1b[0m\r\n")
	}
}

// renderNcduOverlay renders a titled modal overlay inside the body region.
func renderNcduOverlay(sb *strings.Builder, heading string, lines []string, cols, bodyRows int) {
	// Write the heading followed by overlay lines padded to the full viewport.
	all := make([]string, 0, len(lines)+2)
	all = append(all, " "+heading, " "+strings.Repeat("─", min(len(heading)+4, max(cols-2, 1))))
	for _, line := range lines {
		all = append(all, " "+line)
	}
	for r := 0; r < bodyRows; r++ {
		if r < len(all) {
			if r == 0 {
				sb.WriteString("\x1b[1;33m")
			} else {
				sb.WriteString("\x1b[0m")
			}
			sb.WriteString(padOrTrim(all[r], cols))
			sb.WriteString("\x1b[0m\r\n")
		} else {
			sb.WriteString(strings.Repeat(" ", cols))
			sb.WriteString("\r\n")
		}
	}
}

// formatNcduRowLine assembles the columns of one ncdu directory row.
func formatNcduRowLine(row ncdu.Row, mode ncdu.GraphMode, cols int) string {
	// Write the status flag and right-aligned size prefix.
	var b strings.Builder
	b.WriteByte(' ')
	b.WriteRune(row.Flag)
	b.WriteByte(' ')
	b.WriteString(row.SizeText)
	b.WriteByte(' ')

	// Append the usage bar/percent columns and the entry name.
	if !row.IsParent {
		switch mode {
		case ncdu.GraphBarAndPercent:
			b.WriteString(row.BarText)
			b.WriteByte(' ')
			b.WriteString(row.PercentText)
			b.WriteByte(' ')
		case ncdu.GraphBarOnly:
			b.WriteString(row.BarText)
			b.WriteByte(' ')
		case ncdu.GraphPercentOnly:
			b.WriteString(row.PercentText)
			b.WriteByte(' ')
		}
	} else {
		switch mode {
		case ncdu.GraphBarAndPercent:
			b.WriteString(strings.Repeat(" ", 20))
		case ncdu.GraphBarOnly:
			b.WriteString(strings.Repeat(" ", 13))
		case ncdu.GraphPercentOnly:
			b.WriteString(strings.Repeat(" ", 7))
		}
	}
	b.WriteString(row.NameText)
	return padOrTrim(b.String(), cols)
}

// padOrTrim pads s with spaces or truncates it to fit cols terminal columns.
func padOrTrim(s string, cols int) string {
	// Truncate runes past cols or right-pad with spaces.
	runes := []rune(s)
	if len(runes) >= cols {
		return string(runes[:cols])
	}
	return s + strings.Repeat(" ", cols-len(runes))
}
