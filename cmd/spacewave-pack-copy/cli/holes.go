package packcopy_cli

import (
	"bufio"
	"encoding/hex"
	"os"
	"strings"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
)

// holesList writes a pass's holes list. The copy's walk adds holes while its
// committer syncs the list after each pack, so a run killed mid-pass leaves
// every hole found before its last pack on disk. It is safe for concurrent
// use.
type holesList struct {
	// store names the block store on each line.
	store string
	// accepted are the lines a finished copy may list, nil for none. It is set
	// before the first add.
	accepted map[string]struct{}
	// mtx guards refused, f and w.
	mtx sync.Mutex
	// refused counts the holes added that accepted lacks.
	refused int
	// f is the list's file.
	f *os.File
	// w buffers lines until the next sync.
	w *bufio.Writer
}

// createHolesList truncates or creates the holes list at path.
func createHolesList(path, store string) (*holesList, error) {
	// Truncate the file and buffer its lines.
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &holesList{store: store, f: f, w: bufio.NewWriter(f)}, nil
}

// add appends one hole with its reason.
func (h *holesList) add(ref *block.BlockRef, reason string) error {
	// Format the line: the store, the block's key and the reason.
	line := h.store + " " + hex.EncodeToString(packfile.BlockKey(ref.GetHash())) + " " + reason

	// Buffer it until the next sync.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	if _, ok := h.accepted[line]; !ok {
		h.refused++
	}
	_, err := h.w.WriteString(line + "\n")
	return err
}

// refusedCount returns the number of holes added that were not accepted.
func (h *holesList) refusedCount() int {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	return h.refused
}

// readHoles returns the lines of the holes list at path, none for no path. It
// refuses a line with a reason other than reasons.
func readHoles(path string, reasons ...string) (map[string]struct{}, error) {
	// Read the file.
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	// Collect its lines.
	allowed := make(map[string]struct{}, len(reasons))
	for _, reason := range reasons {
		allowed[reason] = struct{}{}
	}
	lines := make(map[string]struct{})
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" {
			reason := line[strings.LastIndexByte(line, ' ')+1:]
			if _, ok := allowed[reason]; !ok {
				return nil, errors.Errorf("only %s may be accepted: %s", strings.Join(reasons, ", "), line)
			}
			lines[line] = struct{}{}
		}
	}
	return lines, nil
}

// sync flushes the buffered lines and syncs the file, so they outlive a
// crash of the process or the host.
func (h *holesList) sync() error {
	// Write the buffered lines to the file, then sync it.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	if err := h.w.Flush(); err != nil {
		return err
	}
	return h.f.Sync()
}

// close closes the file. Call sync first to keep buffered lines.
func (h *holesList) close() {
	_ = h.f.Close()
}
