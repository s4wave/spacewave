package git_lfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/errors"
)

// TestUploadRefusesDamagedObject uploads a damaged local copy of an object. The
// upload must fail and leave nothing visible under the oid, so that an intact
// copy, from another clone, is stored and downloads.
func TestUploadRefusesDamagedObject(t *testing.T) {
	unixFS, _ := newTestUnixFSStore(t)
	for name, store := range map[string]Store{
		"memory": &memStore{objects: map[string][]byte{}},
		"unixfs": unixFS,
	} {
		t.Run(name, func(t *testing.T) {
			// Write the intact copy, and one with its last byte damaged.
			dir := t.TempDir()
			data, oid := testObject(strings.Repeat("large file ", chunkSize/4))
			intact, damaged := filepath.Join(dir, "intact"), filepath.Join(dir, "damaged")
			bad := append(append([]byte(nil), data[:len(data)-1]...), 'x')
			if err := os.WriteFile(intact, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(damaged, bad, 0o600); err != nil {
				t.Fatal(err)
			}

			// Upload the damaged copy, then an empty object with this oid.
			for _, req := range []string{uploadRequest(oid, len(data), damaged), uploadRequest(oid, 0, damaged)} {
				done := completes(runAgent(t, store, dir, initRequest, req, terminateRequest))
				if len(done) != 1 || !strings.Contains(string(done[0].Get("error").GetStringBytes("message")), ErrOidMismatch.Error()) {
					t.Errorf("damaged upload = %v, want %v", done, ErrOidMismatch)
				}
			}
			if has, err := store.Has(t.Context(), oid, int64(len(data))); err != nil || has {
				t.Errorf("Has after a damaged upload = %v, %v, want false", has, err)
			}

			// The intact copy uploads and downloads.
			done := completes(runAgent(t, store, dir,
				initRequest,
				uploadRequest(oid, len(data), intact),
				downloadRequest(oid, len(data)),
				terminateRequest,
			))
			for _, msg := range done {
				if msg.Exists("error") {
					t.Errorf("transfer of the intact copy = %s", msg)
				}
			}
		})
	}
}

// failingReader returns data, then an error in place of the rest.
type failingReader struct {
	data []byte
}

// errReadLost is the failure failingReader injects.
var errReadLost = errors.New("injected read failure")

// Read returns the rest of the data, then fails.
func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, errReadLost
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestInterruptedPutStaysPrivate abandons an upload partway through. Neither a
// new object nor the replacement of a stored one may show.
func TestInterruptedPutStaysPrivate(t *testing.T) {
	// Store a stale object under one of two oids.
	ctx := t.Context()
	store, _ := newTestUnixFSStore(t)
	data, stored := testObject(strings.Repeat("replacement ", chunkSize/4))
	_, missing := testObject("missing")
	const stale = "stale"
	if err := store.Put(ctx, stored, int64(len(stale)), strings.NewReader(stale)); err != nil {
		t.Fatal(err)
	}

	// Fail each upload after its first frames.
	for _, oid := range []string{stored, missing} {
		if err := store.Put(ctx, oid, int64(len(data)), &failingReader{data: data[:2*chunkSize]}); !errors.Is(err, errReadLost) {
			t.Fatalf("Put = %v, want the injected failure", err)
		}
		if has, err := store.Has(ctx, oid, int64(len(data))); err != nil || has {
			t.Errorf("Has after an interrupted Put = %v, %v, want false", has, err)
		}
	}

	// The stale object still reads whole.
	var got strings.Builder
	if err := store.Get(ctx, stored, int64(len(stale)), &got); err != nil || got.String() != stale {
		t.Errorf("Get = %q, %v, want %q", got.String(), err, stale)
	}
}
