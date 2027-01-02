package ncdu

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"
)

// ViewState identifies the active modal state of the ncdu explorer.
type ViewState uint8

const (
	// StateBrowsing shows the interactive directory table.
	StateBrowsing ViewState = iota
	// StateConfirmDelete asks the user to confirm deleting the selected entry.
	StateConfirmDelete
	// StateInfo shows detailed metadata for the selected entry.
	StateInfo
	// StateHelp shows the keybinding reference overlay.
	StateHelp
)

// SortKey selects the column used to order directory entries.
type SortKey uint8

const (
	// SortSize orders entries by recursive byte size (largest first by default).
	SortSize SortKey = iota
	// SortName orders entries alphabetically by name.
	SortName
	// SortItems orders entries by recursive item count.
	SortItems
	// SortMtime orders entries by modification timestamp.
	SortMtime
)

// Label returns a short human-readable label for the sort column.
func (s SortKey) Label() string {
	// Map each sort key to its short header label.
	switch s {
	case SortName:
		return "name"
	case SortItems:
		return "items"
	case SortMtime:
		return "mtime"
	default:
		return "size"
	}
}

// GraphMode selects how the usage bar and percentage columns render.
type GraphMode uint8

const (
	// GraphBarAndPercent renders both the proportional bar and percentage.
	GraphBarAndPercent GraphMode = iota
	// GraphBarOnly renders only the proportional bar.
	GraphBarOnly
	// GraphPercentOnly renders only the percentage column.
	GraphPercentOnly
	// GraphOff hides both graph and percentage columns.
	GraphOff
)

// Row is one projected row in the current directory listing.
type Row struct {
	// IsParent marks the synthetic "/.." entry at the top of subdirectories.
	IsParent bool
	// Node is the backing tree node (nil when IsParent is true).
	Node *Node
	// Flag is a single-character ncdu status indicator (' ', 'e', '!', '@').
	Flag rune
	// SizeText is the right-aligned human-readable size string.
	SizeText string
	// BarText is the proportional bar (e.g. "[######    ]").
	BarText string
	// PercentText is the formatted share of parent total (e.g. " 62.4%").
	PercentText string
	// ItemsText is the formatted item count for directories.
	ItemsText string
	// NameText is the display name (with trailing "/" for directories).
	NameText string
	// Selected reports whether the cursor is currently on this row.
	Selected bool
	// Fraction is this row's share of the largest sibling in [0, 1].
	Fraction float64
}

// Snapshot is an immutable point-in-time view of Model for rendering.
type Snapshot struct {
	// Title is the object/space label shown in the top header.
	Title string
	// CurrentPath is the slash-separated current path inside the object.
	CurrentPath string
	// State is the active modal state.
	State ViewState
	// SortKey is the active sort column.
	SortKey SortKey
	// SortAsc reports whether sorting is ascending.
	SortAsc bool
	// GraphMode is the active bar/percentage display mode.
	GraphMode GraphMode
	// Stats holds live scan progress counters.
	Stats ScanStats
	// DirTotalBytes is the total size of the current directory.
	DirTotalBytes uint64
	// DirTotalItems is the total item count of the current directory.
	DirTotalItems int64
	// Rows are the sorted rows for the current directory.
	Rows []Row
	// Cursor is the selected row index in Rows.
	Cursor int
	// Notice is a transient status or error message shown in the footer.
	Notice string
	// PendingDelete is the node awaiting deletion confirmation, if any.
	PendingDelete *Node
	// SelectedNode is the currently highlighted node (nil on "/..").
	SelectedNode *Node
}

// Model owns the complete ncdu explorer state machine and background scanner.
type Model struct {
	mu            sync.Mutex
	title         string
	rootPrefix    string
	reader        DirReader
	onUpdate      func()
	root          *Node
	current       *Node
	state         ViewState
	sortKey       SortKey
	sortAsc       bool
	graphMode     GraphMode
	cursor        int
	stats         *ScanStats
	notice        string
	pendingDelete *Node
	scanCancel    context.CancelFunc
	baseCtx       context.Context
}

// NewModel constructs a Model rooted at rootPrefix (usually "") over reader.
// Call StartScan to begin populating the tree asynchronously.
func NewModel(ctx context.Context, title, rootPrefix string, reader DirReader, onUpdate func()) *Model {
	// Normalize context and create the root directory node.
	if ctx == nil {
		ctx = context.Background()
	}
	root := &Node{
		Name:  "",
		Path:  strings.Trim(rootPrefix, "/"),
		IsDir: true,
	}
	return &Model{
		title:      title,
		rootPrefix: strings.Trim(rootPrefix, "/"),
		reader:     reader,
		onUpdate:   onUpdate,
		root:       root,
		current:    root,
		state:      StateBrowsing,
		sortKey:    SortSize,
		sortAsc:    false,
		graphMode:  GraphBarAndPercent,
		stats:      &ScanStats{},
		baseCtx:    ctx,
	}
}

// StartScan cancels any prior scan, resets the tree, and scans in the background.
func (m *Model) StartScan() {
	// Cancel any in-flight scan and start a fresh scan context under lock.
	m.mu.Lock()
	if m.scanCancel != nil {
		m.scanCancel()
	}
	scanCtx, cancel := context.WithCancel(m.baseCtx)
	m.scanCancel = cancel

	// Reset the tree root and browsing state.
	root := &Node{
		Name:  "",
		Path:  m.rootPrefix,
		IsDir: true,
	}
	m.root = root
	m.current = root
	m.cursor = 0
	m.state = StateBrowsing
	m.pendingDelete = nil
	m.notice = ""

	// Mark the scan active and release the lock before launching the worker.
	m.stats = &ScanStats{Scanning: true, CurrentPath: root.Path}
	stats := m.stats
	m.mu.Unlock()

	// Run the breadth-first scanner asynchronously.
	go scanTree(scanCtx, m.reader, &m.mu, root, stats, m.onUpdate)
}

// Close stops any active background scan.
func (m *Model) Close() {
	// Cancel the background scanner context if running.
	m.mu.Lock()
	cancel := m.scanCancel
	m.scanCancel = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// MoveUp moves the cursor up one row.
func (m *Model) MoveUp() {
	// Clamp the cursor above zero while browsing.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateBrowsing {
		return
	}
	if m.cursor > 0 {
		m.cursor--
	}
}

// MoveDown moves the cursor down one row.
func (m *Model) MoveDown() {
	// Advance the cursor up to the last row while browsing.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateBrowsing {
		return
	}
	count := m.rowCountLocked()
	if count > 0 && m.cursor < count-1 {
		m.cursor++
	}
}

// PageUp moves the cursor up by delta rows.
func (m *Model) PageUp(delta int) {
	// Move up by delta, clamped at row 0.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateBrowsing {
		return
	}
	m.cursor = max(m.cursor-max(delta, 1), 0)
}

// PageDown moves the cursor down by delta rows.
func (m *Model) PageDown(delta int) {
	// Move down by delta, clamped at the last visible row.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateBrowsing {
		return
	}
	if count := m.rowCountLocked(); count > 0 {
		m.cursor = min(m.cursor+max(delta, 1), count-1)
	}
}

// MoveTop jumps the cursor to the first row.
func (m *Model) MoveTop() {
	// Reset cursor to row 0 while browsing.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == StateBrowsing {
		m.cursor = 0
	}
}

// MoveBottom jumps the cursor to the last row.
func (m *Model) MoveBottom() {
	// Jump cursor to the final row while browsing.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateBrowsing {
		return
	}
	if count := m.rowCountLocked(); count > 0 {
		m.cursor = count - 1
	}
}

// Enter descends into the selected directory, ascends on "/..", or opens info
// on a selected regular file.
func (m *Model) Enter() {
	// Check browsing state and resolve the selected entry.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateBrowsing {
		return
	}
	m.notice = ""
	isParent, node := m.selectedLocked()

	// Ascend on "/..", descend into directories, or open info on files.
	if isParent {
		m.goUpLocked()
		return
	}
	if node == nil {
		return
	}
	if node.IsDir {
		m.current = node
		m.cursor = 0
		return
	}
	m.state = StateInfo
}

// GoUp navigates to the parent directory and selects the child just exited.
func (m *Model) GoUp() {
	// Close overlays first; otherwise navigate up one directory level.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateBrowsing {
		m.state = StateBrowsing
		m.pendingDelete = nil
		return
	}
	m.goUpLocked()
}

// SetSort selects key as the active sort column, toggling direction if already
// active.
func (m *Model) SetSort(key SortKey) {
	// Toggle direction on repeat key, or pick the natural default direction.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sortKey == key {
		m.sortAsc = !m.sortAsc
		return
	}
	m.sortKey = key
	m.sortAsc = (key == SortName)
}

// CycleGraph cycles through the bar and percentage display modes.
func (m *Model) CycleGraph() {
	// Advance GraphMode modulo the four supported modes.
	m.mu.Lock()
	defer m.mu.Unlock()
	m.graphMode = (m.graphMode + 1) % 4
}

// ToggleInfo opens or closes the item detail panel for the selected entry.
func (m *Model) ToggleInfo() {
	// Toggle between browsing and the metadata info overlay.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == StateInfo {
		m.state = StateBrowsing
		return
	}
	if _, node := m.selectedLocked(); node != nil {
		m.state = StateInfo
	}
}

// ToggleHelp opens or closes the keybinding help overlay.
func (m *Model) ToggleHelp() {
	// Toggle between browsing and the help overlay.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == StateHelp {
		m.state = StateBrowsing
		return
	}
	m.state = StateHelp
}

// RequestDelete enters confirmation state for the selected entry.
func (m *Model) RequestDelete() {
	// Require browsing state and a non-parent target node.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateBrowsing {
		return
	}
	_, node := m.selectedLocked()
	if node == nil {
		return
	}
	m.pendingDelete = node
	m.state = StateConfirmDelete
}

// CancelOverlay dismisses any active modal overlay without mutating the tree.
func (m *Model) CancelOverlay() {
	// Return to browsing state and clear any pending delete target.
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = StateBrowsing
	m.pendingDelete = nil
}

// ConfirmDelete deletes the pending target via DirReader.Remove and updates
// ancestor totals in-place on success.
func (m *Model) ConfirmDelete(ctx context.Context) {
	// Capture the pending delete target and return to browsing immediately.
	m.mu.Lock()
	target := m.pendingDelete
	m.pendingDelete = nil
	m.state = StateBrowsing

	// Require a non-root target node before invoking removal.
	if target == nil || target.Parent == nil {
		m.mu.Unlock()
		return
	}
	parent := target.Parent
	parentPath := parent.Path
	name := target.Name
	m.mu.Unlock()

	// Execute the removal against the backing UnixFS reader.
	if err := m.reader.Remove(ctx, parentPath, name); err != nil {
		m.mu.Lock()
		m.notice = fmt.Sprintf("Delete failed: %v", err)
		m.mu.Unlock()
		if m.onUpdate != nil {
			m.onUpdate()
		}
		return
	}

	// Remove the child from the in-memory tree and subtract its totals.
	m.mu.Lock()
	removed := false
	for i, child := range parent.Children {
		if child == target {
			parent.Children = append(parent.Children[:i], parent.Children[i+1:]...)
			removed = true
			break
		}
	}
	if removed {
		deltaItems := target.ItemCount
		if target.IsDir {
			deltaItems++
		}
		addTotals(parent, -int64(target.TotalSize), -deltaItems) //nolint:gosec // size fits int64.

		// Leave the deleted directory if the view entered it meanwhile, then detach
		// it, so a running scan adds nothing more to its former ancestors.
		if m.current.isWithin(target) {
			m.current = parent
			m.cursor = 0
		}
		target.Parent = nil

		// Republish the totals and keep the cursor on a row.
		m.stats.TotalBytes = m.root.TotalSize
		m.stats.TotalItems = m.root.ItemCount
		if count := m.rowCountLocked(); m.cursor >= count && count > 0 {
			m.cursor = count - 1
		}
		m.notice = fmt.Sprintf("Deleted %s", target.Path)
	}
	m.mu.Unlock()
	if m.onUpdate != nil {
		m.onUpdate()
	}
}

// Snapshot builds a consistent render snapshot of the current directory view.
func (m *Model) Snapshot() Snapshot {
	// Lock state and sort the current directory's children for projection.
	m.mu.Lock()
	defer m.mu.Unlock()

	// Resolve the sorted children and clamp the cursor within bounds.
	sorted := m.sortedChildrenLocked()
	hasParent := m.current.Parent != nil
	totalRows := len(sorted)
	if hasParent {
		totalRows++
	}
	if totalRows == 0 {
		m.cursor = 0
	} else if m.cursor >= totalRows {
		m.cursor = totalRows - 1
	}

	// Compute the largest sibling size so the usage bar fills to 100% on top entry.
	var maxSibling uint64
	for _, child := range sorted {
		if child.TotalSize > maxSibling {
			maxSibling = child.TotalSize
		}
	}
	dirTotal := m.current.TotalSize

	// Build projected display rows for "/.." and every sorted child.
	rows := make([]Row, 0, totalRows)
	if hasParent {
		rows = append(rows, Row{
			IsParent: true,
			Flag:     ' ',
			SizeText: strings.Repeat(" ", 9),
			BarText:  strings.Repeat(" ", 12),
			NameText: "/..",
			Selected: m.cursor == 0,
		})
	}
	for i, child := range sorted {
		rowIdx := i
		if hasParent {
			rowIdx++
		}
		barFrac := 0.0
		if maxSibling > 0 {
			barFrac = float64(child.TotalSize) / float64(maxSibling)
		}
		pct := 0.0
		if dirTotal > 0 {
			pct = 100.0 * float64(child.TotalSize) / float64(dirTotal)
		}
		name := child.Name
		flag := ' '
		if child.IsDir {
			name += "/"
			if child.ScanErr != nil {
				flag = '!'
			} else if child.Listed && len(child.Children) == 0 {
				flag = 'e'
			}
		} else if child.IsSymlink {
			name += "@"
			flag = '@'
		}
		itemsText := ""
		if child.IsDir {
			itemsText = FormatCount(child.ItemCount)
		}
		rows = append(rows, Row{
			Node:        child,
			Flag:        flag,
			SizeText:    fmt.Sprintf("%9s", FormatSize(child.TotalSize)),
			BarText:     FormatBar(barFrac, 10),
			PercentText: fmt.Sprintf("%5.1f%%", pct),
			ItemsText:   itemsText,
			NameText:    name,
			Selected:    m.cursor == rowIdx,
			Fraction:    barFrac,
		})
	}

	// Assemble the immutable snapshot for the current directory.
	_, selNode := m.selectedLocked()
	curPath := "/"
	if m.current.Path != "" {
		curPath = "/" + m.current.Path
	}
	return Snapshot{
		Title:         m.title,
		CurrentPath:   curPath,
		State:         m.state,
		SortKey:       m.sortKey,
		SortAsc:       m.sortAsc,
		GraphMode:     m.graphMode,
		Stats:         *m.stats,
		DirTotalBytes: m.current.TotalSize,
		DirTotalItems: m.current.ItemCount,
		Rows:          rows,
		Cursor:        m.cursor,
		Notice:        m.notice,
		PendingDelete: m.pendingDelete,
		SelectedNode:  selNode,
	}
}

// InfoLines returns formatted metadata lines for the currently selected node.
func InfoLines(n *Node) []string {
	// Return a fallback when no entry is selected.
	if n == nil {
		return []string{"No entry selected."}
	}

	// Format type, path, recursive size, items, mode, mtime, and scan errors.
	kind := "file"
	if n.IsDir {
		kind = "directory"
	} else if n.IsSymlink {
		kind = "symlink"
	}
	lines := []string{
		fmt.Sprintf("Name:      %s", n.Name),
		fmt.Sprintf("Path:      /%s", n.Path),
		fmt.Sprintf("Type:      %s", kind),
		fmt.Sprintf("Size:      %s (%d bytes)", FormatSize(n.TotalSize), n.TotalSize),
	}
	if n.IsDir {
		lines = append(lines, fmt.Sprintf("Items:     %d", n.ItemCount))
	}
	if n.Mode != 0 {
		lines = append(lines, fmt.Sprintf("Mode:      %s (%04o)", fs.FileMode(n.Mode).Perm().String(), n.Mode&0o777))
	}
	if !n.ModTime.IsZero() {
		lines = append(lines, fmt.Sprintf("Modified:  %s", n.ModTime.Format(time.RFC3339)))
	}
	if n.ScanErr != nil {
		lines = append(lines, fmt.Sprintf("Error:     %v", n.ScanErr))
	}
	return lines
}

// HelpLines returns the keybinding summary shown in the help overlay.
func HelpLines() []string {
	// List every ncdu navigation, sorting, display, and mutation key.
	return []string{
		"up/down, j/k       Move selection",
		"Enter, right, l    Open directory or inspect file",
		"left, h, Backspace Go to parent directory",
		"g / G              Jump to top / bottom",
		"PgUp / PgDn        Page up / down",
		"s                  Sort by size (toggle asc/desc)",
		"n                  Sort by name (toggle asc/desc)",
		"C                  Sort by item count (toggle asc/desc)",
		"M                  Sort by modified time (toggle asc/desc)",
		"b                  Cycle usage bar / percent display",
		"i                  Toggle item details panel",
		"d                  Delete selected entry (with confirm)",
		"r                  Rescan tree",
		"?                  Toggle this help",
		"q, Ctrl+C          Quit",
	}
}

// FormatSize formats bytes using binary units (B, KiB, MiB, GiB, TiB).
func FormatSize(bytes uint64) string {
	// Keep small values exact in bytes and format larger values with one decimal.
	const unit = 1024.0
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	val := float64(bytes)
	suffixes := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	idx := -1
	for val >= unit && idx < len(suffixes)-1 {
		val /= unit
		idx++
	}
	return fmt.Sprintf("%.1f %s", val, suffixes[idx])
}

// FormatBar renders a classic ncdu bracketed usage bar of inner width cells.
func FormatBar(fraction float64, width int) string {
	// Clamp fraction to [0, 1] and fill proportional '#' cells.
	if width <= 0 {
		return ""
	}
	if fraction < 0 {
		fraction = 0
	} else if fraction > 1 {
		fraction = 1
	}
	filled := min(int(fraction*float64(width)+0.5), width)
	return "[" + strings.Repeat("#", filled) + strings.Repeat(" ", width-filled) + "]"
}

// FormatCount formats a compact item count for directory rows.
func FormatCount(items int64) string {
	// Format small counts verbatim and large counts with K/M suffixes.
	switch {
	case items >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(items)/1_000_000)
	case items >= 10_000:
		return fmt.Sprintf("%.1fK", float64(items)/1_000)
	default:
		return fmt.Sprintf("%d", items)
	}
}

func (m *Model) goUpLocked() {
	// Ascend to the parent directory and re-focus the child directory we left.
	if m.current.Parent == nil {
		return
	}
	prev := m.current
	m.current = prev.Parent
	sorted := m.sortedChildrenLocked()
	offset := 0
	if m.current.Parent != nil {
		offset = 1
	}
	m.cursor = 0
	for i, child := range sorted {
		if child == prev {
			m.cursor = i + offset
			break
		}
	}
}

func (m *Model) rowCountLocked() int {
	// Count sorted children plus the synthetic "/.." row in subdirectories.
	n := len(m.current.Children)
	if m.current.Parent != nil {
		n++
	}
	return n
}

func (m *Model) selectedLocked() (bool, *Node) {
	// Resolve the current cursor against "/.." and the sorted children.
	sorted := m.sortedChildrenLocked()
	idx := m.cursor
	if m.current.Parent != nil {
		if idx == 0 {
			return true, nil
		}
		idx--
	}
	if idx < 0 || idx >= len(sorted) {
		return false, nil
	}
	return false, sorted[idx]
}

func (m *Model) sortedChildrenLocked() []*Node {
	// Clone and sort the current directory's children by the active sort key.
	out := slices.Clone(m.current.Children)
	slices.SortStableFunc(out, func(a, b *Node) int {
		var cmp int
		switch m.sortKey {
		case SortName:
			cmp = strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		case SortItems:
			cmp = compareInt64(a.ItemCount, b.ItemCount)
		case SortMtime:
			cmp = a.ModTime.Compare(b.ModTime)
		default:
			cmp = compareUint64(a.TotalSize, b.TotalSize)
		}
		if cmp == 0 {
			cmp = strings.Compare(a.Name, b.Name)
		} else if !m.sortAsc {
			cmp = -cmp
		}
		return cmp
	})
	return out
}

func compareUint64(a, b uint64) int {
	// Return -1, 0, or +1 for unsigned comparison.
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func compareInt64(a, b int64) int {
	// Return -1, 0, or +1 for signed comparison.
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
