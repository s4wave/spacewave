//go:build !js

package device_reclaim

import (
	"os"

	"github.com/pkg/errors"
)

// StartGate synchronizes process startup with record persistence so a child
// never runs work before its ProcessRecord is durably saved on disk. If the
// parent dies before calling Release, the child sees EOF on ChildRead and exits.
type StartGate struct {
	// ChildRead is passed to the child process; it blocks until 1 byte arrives.
	ChildRead *os.File
	// parentWrite is held by the parent until Record succeeds.
	parentWrite *os.File
}

// PrepareStartGate creates a pipe-backed StartGate.
func PrepareStartGate() (*StartGate, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, errors.Wrap(err, "create start gate pipe")
	}
	return &StartGate{ChildRead: r, parentWrite: w}, nil
}

// SaveAndRelease persists rec into store and only then signals the child to
// proceed. On error it closes the gate without signaling so the child exits.
// Call it after starting the child, which holds its own copy of ChildRead: it
// closes both ends in this process.
func (g *StartGate) SaveAndRelease(store *ProcessStore, rec ProcessRecord) error {
	// Close both ends on every path.
	defer g.Abort()
	if g.parentWrite == nil {
		return errors.New("start gate is closed")
	}

	// Save the record before the child may run.
	if err := store.Record(rec); err != nil {
		return err
	}
	_, err := g.parentWrite.Write([]byte{1})
	return errors.Wrap(err, "release start gate")
}

// Abort closes the gate without sending the go-ahead byte so the child exits.
// It does nothing to a gate that is closed.
func (g *StartGate) Abort() {
	// Close the parent's end, which the child reads as EOF.
	if g.parentWrite != nil {
		_ = g.parentWrite.Close()
		g.parentWrite = nil
	}

	// Close this process's copy of the child's end.
	if g.ChildRead != nil {
		_ = g.ChildRead.Close()
		g.ChildRead = nil
	}
}
