package block_store_sftp

import (
	"context"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// newFailureClient returns a client of srv with one connection.
func newFailureClient(t *testing.T, srv *testServer) *Client {
	t.Helper()
	c, err := NewClient(Config{Addr: srv.addr, User: "user", Password: "pass", HostKey: string(ssh.MarshalAuthorizedKey(srv.key.PublicKey())), Conns: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// plainRename serves renames as a server without the POSIX rename extension
// does: it refuses to rename over a file.
type plainRename struct {
	sftp.FileCmder
	// refuse makes it refuse to move an upload into place at all.
	refuse atomic.Bool
}

// Filecmd runs one command, refusing an upload's rename while refuse is set.
func (p *plainRename) Filecmd(r *sftp.Request) error {
	if p.refuse.Load() && r.Method == "Rename" && strings.Contains(r.Filepath, tempPrefix) && strings.HasSuffix(r.Filepath, "-x") {
		return os.ErrPermission
	}
	return p.FileCmder.Filecmd(r)
}

// TestReplaceKeepsObject replaces an object on a server that refuses to rename
// over one, and checks that a replacement the server then refuses leaves the
// old object, and that neither outcome leaves another file.
func TestReplaceKeepsObject(t *testing.T) {
	// Serve a memory filesystem without the rename extension.
	srv := startTestServer(t)
	h := sftp.InMemHandler()
	cmd := &plainRename{FileCmder: h.FileCmd}
	h.FileCmd = cmd
	srv.handlers = &h
	c := newFailureClient(t, srv)
	if err := c.PutObject(t.Context(), "/b", "x", []byte("old"), ""); err != nil {
		t.Fatal(err)
	}

	// Fail the replacement and read the old object.
	cmd.refuse.Store(true)
	if err := c.PutObject(t.Context(), "/b", "x", []byte("new"), ""); err == nil {
		t.Fatal("refused replacement succeeded")
	}
	checkObject(t, c, "old")

	// Replace it once the server takes the rename.
	cmd.refuse.Store(false)
	if err := c.PutObject(t.Context(), "/b", "x", []byte("new"), ""); err != nil {
		t.Fatal(err)
	}
	checkObject(t, c, "new")
}

// checkObject checks the directory /b holds only the object x with data want.
func checkObject(t *testing.T, c *Client, want string) {
	t.Helper()

	// Read the object.
	body, err := c.GetObject(t.Context(), "/b", "x")
	if err != nil {
		t.Fatalf("read the object: %v; want %q", err, want)
	}
	if got, err := io.ReadAll(body); err != nil || string(got) != want {
		t.Fatalf("object = %q, %v; want %q", got, err, want)
	}

	// List the directory, temporary files included.
	err = c.do(t.Context(), func(cn *conn) error {
		infos, err := cn.sftp.ReadDir("/b")
		if err == nil && len(infos) != 1 {
			t.Errorf("server holds %d files; want the object alone", len(infos))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestListCallbackErrorEndsListing checks that an error of the callback ends
// the listing after one call.
func TestListCallbackErrorEndsListing(t *testing.T) {
	// Store two objects.
	c, dir := newFailureClient(t, startTestServer(t)), t.TempDir()
	for _, key := range []string{"d/x", "d/y"} {
		if err := c.PutObject(t.Context(), dir, key, []byte("data"), ""); err != nil {
			t.Fatal(err)
		}
	}

	// Stop the listing at the first object.
	stop, calls := errors.New("stop"), 0
	err := c.ListObjects(t.Context(), dir, "", func(string, int64) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("listing = %v after %d calls; want the callback's error after one", err, calls)
	}
}

// TestRangeReadOutlivedByServer ends the context of range reads in flight and
// uses what they return at once, which the race detector checks against the
// read still running on the connection.
func TestRangeReadOutlivedByServer(t *testing.T) {
	// Store one object of a megabyte.
	const size = 1 << 20
	c, dir := newFailureClient(t, startTestServer(t)), t.TempDir()
	if err := c.PutObject(t.Context(), dir, "x", make([]byte, size), ""); err != nil {
		t.Fatal(err)
	}

	// Read it under contexts that end at ever later points of the read.
	canceled := 0
	for i := range 200 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Duration(i)*50*time.Microsecond)
		out, err := c.GetObjectRange(ctx, dir, "x", 0, size)
		cancel()
		if err != nil {
			canceled++
			if out != nil {
				t.Fatalf("failed read returned %d bytes", len(out))
			}
			continue
		}
		if len(out) != size {
			t.Fatalf("read %d bytes, want %d", len(out), size)
		}
	}
	if canceled == 0 {
		t.Fatal("no read was canceled")
	}
}
