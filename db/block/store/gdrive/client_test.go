package block_store_gdrive

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"golang.org/x/time/rate"
)

// unit is the resumable chunk multiple.
const unit = gdrivetest.ChunkUnit

// testCredentials numbers the credentials of the test clients, so each
// client paces alone.
var testCredentials atomic.Int64

// newTestClient builds a client of the fake Drive's root with the chunk size
// and fast backoff.
func newTestClient(t *testing.T, srv *gdrivetest.Server, chunk int) *Client {
	t.Helper()
	c, err := NewClient(Config{
		RootFolderID: srv.RootID(),
		Credential:   "test-" + strconv.FormatInt(testCredentials.Add(1), 10),
		Token:        func(context.Context) (string, error) { return "token", nil },
		Endpoint:     srv.URL(),
		HTTPClient:   srv.HTTPClient(),
		ChunkSize:    chunk,
		MinBackoff:   time.Millisecond,
		MaxBackoff:   4 * time.Millisecond,
		MaxAttempts:  6,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// randomData returns n random bytes.
func randomData(t *testing.T, n int) []byte {
	t.Helper()
	data := make([]byte, n)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

// readBack checks the key reads whole as data through a client with no cache.
func readBack(t *testing.T, srv *gdrivetest.Server, key string, data []byte) {
	// Read the object whole from a fresh client.
	t.Helper()
	c := newTestClient(t, srv, unit)
	body, err := c.GetObject(t.Context(), "", key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	defer body.Close()

	// Compare it with the data written.
	got, err := io.ReadAll(body)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%s read %d bytes, %v; want the %d written", key, len(got), err, len(data))
	}
}

// visible counts the files at the key's path.
func visible(srv *gdrivetest.Server, key string) int {
	return len(srv.Lookup(key))
}

// TestClientObjects walks the object contract: nested writes, whole and range
// reads, listing in key order with paging and a narrow query, the folder
// cache, and missing keys.
func TestClientObjects(t *testing.T) {
	ctx := t.Context()
	srv := gdrivetest.New(t)
	c := newTestClient(t, srv, unit)

	// Write objects into folders that do not exist yet.
	data := bytes.Repeat([]byte("0123456789"), 100)
	keys := []string{"w/packs/b", "w/packs/a", "w/entries/a", "other/x"}
	for _, key := range keys {
		if err := c.PutObject(ctx, "", key, data, ""); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(srv.Lookup("w")); n != 1 {
		t.Fatalf("%d folders named w; want one", n)
	}

	// Read ranges inside, across and past the end, and the whole object.
	for _, tc := range []struct {
		off  int64
		n    int
		want string
	}{{3, 4, "3456"}, {995, 100, "56789"}, {1000, 4, ""}, {2000, 4, ""}, {0, 1, "0"}} {
		got, err := c.GetObjectRange(ctx, "", "w/packs/a", tc.off, tc.n)
		if err != nil || string(got) != tc.want {
			t.Fatalf("range %d+%d = %q, %v; want %q", tc.off, tc.n, got, err, tc.want)
		}
	}
	readBack(t, srv, "w/packs/b", data)

	// List from a fresh client, a page of one file at a time.
	srv.SetMaxPageSize(1)
	srv.ResetCalls()
	lister := newTestClient(t, srv, unit)
	var listed []string
	err := lister.ListObjects(ctx, "", "w/", func(key string, size int64) error {
		if size != int64(len(data)) {
			t.Fatalf("size of %s = %d", key, size)
		}
		listed = append(listed, key)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(listed, ",") != "w/entries/a,w/packs/a,w/packs/b" {
		t.Fatalf("listed %v", listed)
	}

	// Check every listing call pages by 1000 with the narrow fields and a
	// parents query, and that the pages were followed.
	paged := 0
	for _, call := range srv.Calls() {
		if call.Kind != gdrivetest.KindList {
			continue
		}
		q := call.Query
		if q.Get("pageSize") != "1000" || q.Get("fields") != listFields || !strings.Contains(q.Get("q"), "' in parents and ") || !strings.HasSuffix(q.Get("q"), "trashed=false") {
			t.Fatalf("list call %v", q)
		}
		if q.Get("pageToken") != "" {
			paged++
		}
	}
	if paged == 0 {
		t.Fatal("the listing followed no page token")
	}
	srv.SetMaxPageSize(1000)

	// A listed name reads with one media call and no lookup.
	srv.ResetCalls()
	if got, err := lister.GetObjectRange(ctx, "", "w/packs/a", 0, 4); err != nil || string(got) != "0123" {
		t.Fatalf("cached read = %q, %v", got, err)
	}
	if srv.Count(gdrivetest.KindList) != 0 || srv.Count(gdrivetest.KindMedia) != 1 {
		t.Fatalf("cached read made %d lists and %d downloads", srv.Count(gdrivetest.KindList), srv.Count(gdrivetest.KindMedia))
	}

	// A name prefix filters the listing; a missing folder lists nothing.
	listed = nil
	collect := func(key string, _ int64) error { listed = append(listed, key); return nil }
	if err := lister.ListObjects(ctx, "", "w/packs/a", collect); err != nil || len(listed) != 1 {
		t.Fatalf("list w/packs/a = %v, %v", listed, err)
	}
	listed = nil
	if err := lister.ListObjects(ctx, "", "none/", collect); err != nil || len(listed) != 0 {
		t.Fatalf("list none/ = %v, %v", listed, err)
	}

	// A missing key, in a known or a missing folder, is not found.
	for _, key := range []string{"w/packs/none", "none/x"} {
		if _, err := c.GetObjectRange(ctx, "", key, 0, 4); !errors.Is(err, block_store_s3.ErrNotFound) {
			t.Fatalf("missing %s: %v", key, err)
		}
	}
	if _, err := c.GetObjectRange(ctx, "", "w//a", 0, 4); err == nil {
		t.Fatal("a key with an empty segment was accepted")
	}
}

// TestUploadSizes checks the chunk size: up to one chunk goes in one
// multipart request, more through a resumable session, and each file carries
// its key and SHA-256.
func TestUploadSizes(t *testing.T) {
	ctx := t.Context()
	srv := gdrivetest.New(t)
	c := newTestClient(t, srv, unit)

	// One chunk exactly uploads in one multipart request.
	small := randomData(t, unit)
	if err := c.PutObject(ctx, "", "packs/small", small, ""); err != nil {
		t.Fatal(err)
	}
	if srv.Count(gdrivetest.KindMultipart) != 1 || srv.Count(gdrivetest.KindResumable) != 0 {
		t.Fatalf("one chunk made %d multipart and %d resumable uploads", srv.Count(gdrivetest.KindMultipart), srv.Count(gdrivetest.KindResumable))
	}

	// One byte more uploads in two chunks of one session.
	large := randomData(t, unit+1)
	if err := c.PutObject(ctx, "", "packs/large", large, ""); err != nil {
		t.Fatal(err)
	}
	if srv.Count(gdrivetest.KindResumable) != 1 || srv.Count(gdrivetest.KindChunk) != 2 {
		t.Fatalf("a chunk and a byte made %d sessions and %d chunks", srv.Count(gdrivetest.KindResumable), srv.Count(gdrivetest.KindChunk))
	}

	// Each file carries its key and SHA-256 and reads back.
	for key, data := range map[string][]byte{"packs/small": small, "packs/large": large} {
		files := srv.Lookup(key)
		sum := sha256.Sum256(data)
		if len(files) != 1 || files[0].AppProperties[propKey] != key || files[0].AppProperties[propSHA256] != hex.EncodeToString(sum[:]) {
			t.Fatalf("%s files = %v", key, files)
		}
		readBack(t, srv, key, data)
	}

	// Writing the same bytes again makes no upload.
	srv.ResetCalls()
	if err := c.PutObject(ctx, "", "packs/small", small, ""); err != nil {
		t.Fatal(err)
	}
	if n := len(srv.Calls()); n != 0 {
		t.Fatalf("a repeated write made %d calls", n)
	}

	// The default chunk is 8 MiB, and a chunk off the 256 KiB grid is refused.
	def, err := NewClient(Config{RootFolderID: "root"})
	if err != nil || def.chunkSize != 8<<20 {
		t.Fatalf("default chunk = %v, %v", def, err)
	}
	if _, err := NewClient(Config{RootFolderID: "root", ChunkSize: unit + 1}); err == nil {
		t.Fatal("a chunk size off the 256 KiB grid was accepted")
	}
}

// resumableChunk is the chunk of the resumable tests: two units, so a drop
// partway through a chunk leaves a confirmed offset inside it.
const resumableChunk = 2 * unit

// resumableData returns an object of three chunks, the last short.
func resumableData(t *testing.T) ([]byte, []int64) {
	return randomData(t, 5*unit+100), []int64{0, 2 * unit, 4 * unit}
}

// TestUploadKilled kills an upload at each chunk: no file becomes visible,
// and a later write of the key succeeds with one file.
func TestUploadKilled(t *testing.T) {
	srv := gdrivetest.New(t)
	c := newTestClient(t, srv, resumableChunk)
	data, starts := resumableData(t)
	for i, start := range starts {
		key := "packs/killed" + strconv.Itoa(i)

		// Cancel the writer while the chunk is in flight and drop it.
		ctx, cancel := context.WithCancel(t.Context())
		srv.Inject(gdrivetest.ChunkAt(start), gdrivetest.Fault{Drop: true, DropAfter: unit, Hook: cancel})
		if err := c.PutObject(ctx, "", key, data, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("chunk %d: killed upload = %v", i, err)
		}
		cancel()
		if n := visible(srv, key); n != 0 {
			t.Fatalf("chunk %d: %d files visible after the kill", i, n)
		}

		// Write the key again: one complete file appears.
		if err := c.PutObject(t.Context(), "", key, data, ""); err != nil {
			t.Fatalf("chunk %d: rewrite: %v", i, err)
		}
		if n := visible(srv, key); n != 1 {
			t.Fatalf("chunk %d: %d files after the rewrite", i, n)
		}
		readBack(t, srv, key, data)
	}
}

// TestUploadResumesDroppedChunk drops the connection partway through each
// chunk: the upload asks the session for its offset and resumes from the
// bytes it kept, inside the chunk, without starting over.
func TestUploadResumesDroppedChunk(t *testing.T) {
	data, starts := resumableData(t)
	for i, start := range starts {
		srv := gdrivetest.New(t)
		c := newTestClient(t, srv, resumableChunk)
		key := "packs/dropped" + strconv.Itoa(i)

		// Drop the chunk after one and a half units, checking nothing is
		// visible at the drop.
		seen := -1
		srv.Inject(gdrivetest.ChunkAt(start), gdrivetest.Fault{Drop: true, DropAfter: unit + unit/2, Hook: func() { seen = visible(srv, key) }})
		if err := c.PutObject(t.Context(), "", key, data, ""); err != nil {
			t.Fatalf("chunk %d: %v", i, err)
		}
		if seen != 0 {
			t.Fatalf("chunk %d: %d files visible at the drop", i, seen)
		}

		// The session resumed at the kept unit inside the chunk, in one session.
		if srv.Count(gdrivetest.KindStatus) == 0 || srv.Count(gdrivetest.KindResumable) != 1 {
			t.Fatalf("chunk %d: %d status queries, %d sessions", i, srv.Count(gdrivetest.KindStatus), srv.Count(gdrivetest.KindResumable))
		}
		resumed := false
		for _, call := range srv.Calls() {
			resumed = resumed || (call.Kind == gdrivetest.KindChunk && call.Start == start+unit)
		}
		if !resumed || countChunksAt(srv, 0) != 1 {
			t.Fatalf("chunk %d: resumed at the kept offset %v, %d chunks at 0", i, resumed, countChunksAt(srv, 0))
		}
		if n := visible(srv, key); n != 1 {
			t.Fatalf("chunk %d: %d files", i, n)
		}
		readBack(t, srv, key, data)
	}
}

// countChunksAt counts the chunks sent starting at start.
func countChunksAt(srv *gdrivetest.Server, start int64) int {
	n := 0
	for _, call := range srv.Calls() {
		if call.Kind == gdrivetest.KindChunk && call.Start == start {
			n++
		}
	}
	return n
}

// TestUploadRestartsGoneSession answers a chunk with a 404 on the session
// URI at each chunk: the upload opens a new session and starts from byte 0.
func TestUploadRestartsGoneSession(t *testing.T) {
	data, starts := resumableData(t)
	for i, start := range starts {
		// Forget the session at the chunk.
		srv := gdrivetest.New(t)
		c := newTestClient(t, srv, resumableChunk)
		key := "packs/gone" + strconv.Itoa(i)
		srv.Inject(gdrivetest.ChunkAt(start), gdrivetest.SessionGoneFault())
		if err := c.PutObject(t.Context(), "", key, data, ""); err != nil {
			t.Fatalf("chunk %d: %v", i, err)
		}

		// A second session sent the data from byte 0 into one file.
		if srv.Count(gdrivetest.KindResumable) != 2 || countChunksAt(srv, 0) != 2 {
			t.Fatalf("chunk %d: %d sessions, %d chunks at 0", i, srv.Count(gdrivetest.KindResumable), countChunksAt(srv, 0))
		}
		if n := visible(srv, key); n != 1 {
			t.Fatalf("chunk %d: %d files", i, n)
		}
		readBack(t, srv, key, data)
	}
}

// TestUploadLostFinalReply loses the reply to the last chunk: the status
// query finds the created file and nothing is sent again.
func TestUploadLostFinalReply(t *testing.T) {
	srv := gdrivetest.New(t)
	c := newTestClient(t, srv, resumableChunk)
	data, starts := resumableData(t)
	srv.Inject(gdrivetest.ChunkAt(starts[2]), gdrivetest.LostReplyFault())
	if err := c.PutObject(t.Context(), "", "packs/final", data, ""); err != nil {
		t.Fatal(err)
	}
	if visible(srv, "packs/final") != 1 || countChunksAt(srv, starts[2]) != 1 || srv.Count(gdrivetest.KindStatus) != 1 {
		t.Fatalf("%d files, %d final chunks, %d status queries", visible(srv, "packs/final"), countChunksAt(srv, starts[2]), srv.Count(gdrivetest.KindStatus))
	}
	readBack(t, srv, "packs/final", data)
}

// TestRetriesBackOff answers each kind of call with two rate limit or server
// errors: the call backs off and succeeds.
func TestRetriesBackOff(t *testing.T) {
	faults := map[string]gdrivetest.Fault{
		"403-rate":      gdrivetest.RateLimitFault(),
		"403-user-rate": gdrivetest.UserRateLimitFault(),
		"429":           gdrivetest.TooManyRequestsFault(),
		"503":           gdrivetest.ServerErrorFault(),
	}
	big := randomData(t, 2*unit+10)
	ops := map[string]func(ctx context.Context, c *Client) error{
		gdrivetest.KindMultipart: func(ctx context.Context, c *Client) error {
			return c.PutObject(ctx, "", "packs/new", []byte("small"), "")
		},
		gdrivetest.KindResumable: func(ctx context.Context, c *Client) error {
			return c.PutObject(ctx, "", "packs/big", big, "")
		},
		gdrivetest.KindChunk: func(ctx context.Context, c *Client) error {
			return c.PutObject(ctx, "", "packs/big", big, "")
		},
		gdrivetest.KindCreate: func(ctx context.Context, c *Client) error {
			return c.PutObject(ctx, "", "newdir/x", []byte("small"), "")
		},
		gdrivetest.KindList: func(ctx context.Context, c *Client) error {
			return c.ListObjects(ctx, "", "packs/", func(string, int64) error { return nil })
		},
		gdrivetest.KindMedia: func(ctx context.Context, c *Client) error {
			got, err := c.GetObjectRange(ctx, "", "packs/old", 1, 3)
			if err == nil && string(got) != "ld!" {
				err = errors.Errorf("read %q", got)
			}
			return err
		},
	}
	for name, fault := range faults {
		for kind, op := range ops {
			t.Run(name+"/"+kind, func(t *testing.T) {
				// Seed a folder and an object.
				srv := gdrivetest.New(t)
				if err := newTestClient(t, srv, unit).PutObject(t.Context(), "", "packs/old", []byte("old!"), ""); err != nil {
					t.Fatal(err)
				}

				// Fail the first two calls of the kind, then succeed.
				srv.Inject(gdrivetest.OfKind(kind), fault, fault)
				if err := op(t.Context(), newTestClient(t, srv, unit)); err != nil {
					t.Fatal(err)
				}
				if n := srv.PendingFaults(); n != 0 {
					t.Fatalf("%d faults never met", n)
				}
			})
		}
	}
}

// TestFatalUploadAnswers answers uploads with the daily upload limit and a
// full quota: each returns its typed error after one call.
func TestFatalUploadAnswers(t *testing.T) {
	cases := map[string]struct {
		fault gdrivetest.Fault
		want  error
	}{
		"upload-limit": {gdrivetest.UploadLimitFault(), ErrUploadLimit},
		"quota-full":   {gdrivetest.QuotaFullFault(), ErrQuotaFull},
	}
	big := randomData(t, 2*unit+10)
	for name, tc := range cases {
		for _, kind := range []string{gdrivetest.KindMultipart, gdrivetest.KindResumable, gdrivetest.KindChunk} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				// Refuse the first upload call of the kind.
				srv := gdrivetest.New(t)
				c := newTestClient(t, srv, unit)
				data := []byte("small")
				if kind != gdrivetest.KindMultipart {
					data = big
				}
				srv.Inject(gdrivetest.OfKind(kind), tc.fault)
				err := c.PutObject(t.Context(), "", "packs/x", data, "")

				// The error is typed, made one call, and left no file.
				if !errors.Is(err, tc.want) {
					t.Fatalf("put = %v; want %v", err, tc.want)
				}
				if n := srv.Count(kind); n != 1 {
					t.Fatalf("%d %s calls; want one, without retries", n, kind)
				}
				if visible(srv, "packs/x") != 0 {
					t.Fatal("a refused upload left a file")
				}
			})
		}
	}

	// The upload limit's answer to a call that is no upload is a rate limit,
	// which backs off and succeeds.
	t.Run("upload-limit-on-list", func(t *testing.T) {
		srv := gdrivetest.New(t)
		c := newTestClient(t, srv, unit)
		srv.Inject(gdrivetest.OfKind(gdrivetest.KindList), gdrivetest.UploadLimitFault())
		if err := c.ListObjects(t.Context(), "", "", func(string, int64) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if srv.Count(gdrivetest.KindList) != 2 {
			t.Fatalf("%d list calls; want a retry", srv.Count(gdrivetest.KindList))
		}
	})
}

// TestDuplicateNames resolves files of one name to the newest whose size and
// MD5 match its appProperties, whether a corrupt upload, a planted file or a
// replacement made the duplicates, and checks a lost upload reply leaves one
// file.
func TestDuplicateNames(t *testing.T) {
	ctx := t.Context()
	srv := gdrivetest.New(t)
	c := newTestClient(t, srv, unit)

	// Plant newer files of a written key's name that do not hold what their
	// appProperties claim, claim another key, or claim nothing.
	data := []byte("the real object")
	if err := c.PutObject(ctx, "", "packs/a", data, ""); err != nil {
		t.Fatal(err)
	}
	props := srv.Lookup("packs/a")[0].AppProperties
	packs := srv.Lookup("packs")[0].ID
	srv.AddFile(packs, "a", []byte("the fake object"), props)
	other := map[string]string{propKey: "packs/b", propSize: "4", propMD5: "x"}
	srv.AddFile(packs, "a", []byte("abcd"), other)
	srv.AddFile(packs, "a", []byte("no properties"), nil)
	if n := visible(srv, "packs/a"); n != 4 {
		t.Fatalf("%d files named a", n)
	}

	// A fresh client reads and lists the real one alone.
	readBack(t, srv, "packs/a", data)
	var listed []string
	err := newTestClient(t, srv, unit).ListObjects(ctx, "", "packs/", func(key string, size int64) error {
		if size != int64(len(data)) {
			t.Fatalf("listed size %d", size)
		}
		listed = append(listed, key)
		return nil
	})
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed %v, %v", listed, err)
	}

	// An upload Drive stored corrupt is retried and the good copy wins.
	srv.Inject(gdrivetest.OfKind(gdrivetest.KindMultipart), gdrivetest.Fault{Corrupt: true})
	if err := c.PutObject(ctx, "", "packs/b", data, ""); err != nil {
		t.Fatal(err)
	}
	if n := visible(srv, "packs/b"); n != 2 {
		t.Fatalf("%d files named b; want the corrupt and the good", n)
	}
	readBack(t, srv, "packs/b", data)

	// An upload whose reply was lost is found, not sent again.
	srv.ResetCalls()
	srv.Inject(gdrivetest.OfKind(gdrivetest.KindMultipart), gdrivetest.LostReplyFault())
	if err := c.PutObject(ctx, "", "packs/c", data, ""); err != nil {
		t.Fatal(err)
	}
	if srv.Count(gdrivetest.KindMultipart) != 1 || visible(srv, "packs/c") != 1 {
		t.Fatalf("%d uploads, %d files", srv.Count(gdrivetest.KindMultipart), visible(srv, "packs/c"))
	}

	// A replacement is the newest valid file, so it wins.
	if err := c.PutObject(ctx, "", "packs/a", []byte("replaced"), ""); err != nil {
		t.Fatal(err)
	}
	readBack(t, srv, "packs/a", []byte("replaced"))
}

// TestFolderRaceSettlesOnEarliest checks that a client resolves a folder to the
// one every later client does when its create failed after taking effect, and
// when another client made the folder in the same moment: a file put in any
// other folder is lost to them.
func TestFolderRaceSettlesOnEarliest(t *testing.T) {
	// put answers one folder create with fault after another writer made the
	// folder, and checks both writers' objects.
	put := func(t *testing.T, fault gdrivetest.Fault) {
		// Let the other writer's folder appear during the create.
		srv := gdrivetest.New(t)
		other := newTestClient(t, srv, unit)
		fault.Hook = func() {
			if err := other.PutObject(t.Context(), "", "packs/other", []byte("other"), ""); err != nil {
				t.Error(err)
			}
		}
		srv.Inject(gdrivetest.OfKind(gdrivetest.KindCreate), fault)

		// Put an object under the folder and read both with a fresh client.
		c := newTestClient(t, srv, unit)
		if err := c.PutObject(t.Context(), "", "packs/mine", []byte("mine"), ""); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"mine", "other"} {
			readBack(t, srv, "packs/"+name, []byte(name))
		}
	}

	// Answer the create, or fail it as a server whose work took effect does.
	t.Run("created", func(t *testing.T) { put(t, gdrivetest.Fault{}) })
	t.Run("failed", func(t *testing.T) { put(t, gdrivetest.ServerErrorFault()) })
}

// TestDeleteRefused checks DeleteObject refuses without a call.
func TestDeleteRefused(t *testing.T) {
	srv := gdrivetest.New(t)
	c := newTestClient(t, srv, unit)
	if err := c.PutObject(t.Context(), "", "packs/a", []byte("a"), ""); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteObject(t.Context(), "", "packs/a"); !errors.Is(err, ErrDeleteRefused) {
		t.Fatalf("delete = %v", err)
	}
	if srv.Count(gdrivetest.KindDelete) != 0 || visible(srv, "packs/a") != 1 {
		t.Fatal("the delete reached the server")
	}
}

// TestPacerPerCredential checks clients of one credential share a pacer of
// one call per 100 ms with a burst of 100.
func TestPacerPerCredential(t *testing.T) {
	a, b, other := pacerFor("cred-a"), pacerFor("cred-a"), pacerFor("cred-b")
	anon1, anon2 := pacerFor(""), pacerFor("")
	if a != b || a == other || anon1 == anon2 {
		t.Fatal("pacers are not one per credential")
	}
	if a.Limit() != rate.Every(100*time.Millisecond) || a.Burst() != 100 {
		t.Fatalf("pacer limit %v burst %d", a.Limit(), a.Burst())
	}
}

// stallOnce is a transport that leaves its first upload unanswered until the
// request ends, and passes every other request on.
type stallOnce struct {
	http.RoundTripper
	// stalled is set once an upload was left unanswered.
	stalled atomic.Bool
}

// RoundTrip sends the request, or stalls the first upload.
func (s *stallOnce) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "/upload/") && s.stalled.CompareAndSwap(false, true) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	return s.RoundTripper.RoundTrip(req)
}

// TestStalledUploadRetries checks that an upload Drive never answers ends at
// the call timeout and that the retry writes the object once.
func TestStalledUploadRetries(t *testing.T) {
	// Stall the first upload of a client with a short call timeout.
	srv := gdrivetest.New(t)
	c := newTestClient(t, srv, unit)
	base := srv.HTTPClient()
	next := base.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	stall := &stallOnce{RoundTripper: next}
	c.http, c.callTimeout = &http.Client{Transport: stall}, 500*time.Millisecond

	// Write an object through the stall.
	data := randomData(t, 100)
	if err := c.PutObject(t.Context(), "", "w/a", data, ""); err != nil {
		t.Fatal(err)
	}
	if !stall.stalled.Load() || visible(srv, "w/a") != 1 {
		t.Fatalf("stalled %v, %d files; want one file after a stall", stall.stalled.Load(), visible(srv, "w/a"))
	}
	readBack(t, srv, "w/a", data)
}
