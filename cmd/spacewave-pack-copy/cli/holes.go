package packcopy_cli

import (
	"bufio"
	"encoding/hex"
	"os"
	"sync"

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
	// mtx guards f and w.
	mtx sync.Mutex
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
	line := h.store + " " + hex.EncodeToString(packfile.BlockKey(ref.GetHash())) + " " + reason + "\n"

	// Buffer it until the next sync.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	_, err := h.w.WriteString(line)
	return err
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
