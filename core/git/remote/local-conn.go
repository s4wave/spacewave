package git_remote

import (
	"io"

	"github.com/go-git/go-git/v6/plumbing/transport"
)

// localConn is the client side of one in-process upload-pack.
type localConn struct {
	// w carries the client's requests to the server.
	w *io.PipeWriter
	// sr reads the server's responses.
	sr *io.PipeReader
	// done closes when the server goroutine returns.
	done chan struct{}
}

// Reader returns the server's response stream.
func (c *localConn) Reader() io.Reader {
	return c.sr
}

// Writer returns the client's request stream.
func (c *localConn) Writer() io.WriteCloser {
	return c.w
}

// Close ends both streams and waits for the server goroutine to return.
func (c *localConn) Close() error {
	_ = c.w.Close()
	err := c.sr.Close()
	<-c.done
	return err
}

// _ is a type assertion
var _ transport.Conn = (*localConn)(nil)
