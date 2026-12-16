package git_block

import (
	"io"

	"github.com/go-git/go-git/v6/plumbing"
)

// rawObjectWriter writes the data of one raw object and stores it on Close.
type rawObjectWriter struct {
	// store is the Store the object is saved into on Close.
	store *Store
	// obj is the pending encoded object that buffers the written data.
	obj plumbing.EncodedObject
	// w is the data writer of obj.
	w io.WriteCloser
}

// newRawObjectWriter constructs a rawObjectWriter over the data writer of obj.
func newRawObjectWriter(store *Store, obj plumbing.EncodedObject, w io.WriteCloser) *rawObjectWriter {
	return &rawObjectWriter{store: store, obj: obj, w: w}
}

// Write appends data to the pending raw object.
func (w *rawObjectWriter) Write(p []byte) (int, error) {
	return w.w.Write(p)
}

// Close closes the data writer and stores the completed object.
func (w *rawObjectWriter) Close() error {
	// Finish the data writer before the object is stored.
	if err := w.w.Close(); err != nil {
		return err
	}

	// Save the completed object into the Store.
	_, err := w.store.SetEncodedObject(w.obj)
	return err
}

var _ io.WriteCloser = (*rawObjectWriter)(nil)
