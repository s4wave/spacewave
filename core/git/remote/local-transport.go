package git_remote

import (
	"context"
	"io"

	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/go-git/go-git/v6/utils/ioutil"
	"github.com/pkg/errors"
)

// LocalTransport serves upload-pack in process from one open local
// repository, reusing the deltas its packs already store.
//
// go-git's file transport encodes with delta compression skipped, which
// resolves every stored delta to its full object and keeps all of them until
// the pack ends: a 470 MiB repository pushed that way passed 9 GiB of heap.
// LocalTransport instead encodes with a one-object window, so stored deltas
// are copied as deltas, no new delta search runs, and the pack stays near the
// size of the source packs. Only the upload-pack service is served.
type LocalTransport struct {
	// st is the delta-reusing view of the local repository's storage. The
	// helper owns the repository, so sessions never close it.
	st *DeltaReuseStorer
}

// NewLocalTransport constructs a LocalTransport serving st.
func NewLocalTransport(st *DeltaReuseStorer) *LocalTransport {
	return &LocalTransport{st: st}
}

// Handshake starts upload-pack on in-process pipes and opens a session on it.
func (t *LocalTransport) Handshake(ctx context.Context, req *transport.Request) (transport.Session, error) {
	conn, err := t.Connect(ctx, req)
	if err != nil {
		return nil, err
	}
	return transport.NewStreamSession(conn, req.Command)
}

// Connect starts upload-pack on in-process pipes and returns its connection.
func (t *LocalTransport) Connect(ctx context.Context, req *transport.Request) (transport.Conn, error) {
	// Serve only fetches: the helper never pushes into the local repository.
	if req.Command != transport.UploadPackService {
		return nil, errors.Wrap(transport.ErrCommandUnsupported, req.Command)
	}

	// Run upload-pack until the client closes its request stream. The server
	// goroutine owns both pipe ends it is handed, so its error reaches the
	// client's reader instead of a plain EOF.
	pr, pw := io.Pipe()
	sr, sw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := transport.UploadPack(ctx, t.st, io.NopCloser(pr), ioutil.WriteNopCloser(sw), &transport.UploadPackRequest{
			GitProtocol: transport.GitProtocolEnv(req.Protocol),
		})
		_ = sw.CloseWithError(err)
		_ = pr.Close()
	}()
	return &localConn{w: pw, sr: sr, done: done}, nil
}

// _ is a type assertion
var (
	_ transport.Transport = (*LocalTransport)(nil)
	_ transport.Connector = (*LocalTransport)(nil)
)
