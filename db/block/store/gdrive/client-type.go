package block_store_gdrive

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"golang.org/x/time/rate"
)

// Client is a block_store_s3.ObjectStore in a Google Drive folder. The bucket
// argument of its methods is ignored: the root folder is the bucket.
type Client struct {
	// http sends the requests.
	http *http.Client
	// token authorizes the requests when set.
	token func(ctx context.Context) (string, error)
	// unauthorized drops a refused access token when set.
	unauthorized func(accessToken string)
	// pacer spaces the calls of the client's credential.
	pacer *rate.Limiter
	// filesURL and uploadURL are the files and upload collection URLs.
	filesURL, uploadURL string
	// chunkSize is the resumable chunk and the largest multipart upload.
	chunkSize int
	// minBackoff, maxBackoff and maxAttempts bound the retries.
	minBackoff, maxBackoff time.Duration
	maxAttempts            int
	// callTimeout is how long one attempt waits for an answer.
	callTimeout time.Duration

	// mtx guards folders and lookups.
	mtx sync.Mutex
	// folders holds the known folders by slash path below the root, the root
	// at "".
	folders map[string]*folder
	// lookups holds the folder resolutions in flight by path.
	lookups map[string]*folderLookup
}

// GetObject opens the body of the object's file.
func (c *Client) GetObject(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	// Resolve the key to its file.
	fld, file, err := c.lookupFile(ctx, key)
	if err != nil {
		return nil, err
	}

	// Open the media, retrying until the server answers.
	var body io.ReadCloser
	err = c.retry(ctx, func() error {
		resp, err := c.getMedia(ctx, file.ID, "")
		if err == nil {
			body = resp.Body
		}
		return err
	})
	if errors.Is(err, block_store_s3.ErrNotFound) {
		c.forgetFile(fld, file)
	}
	return body, errors.Wrapf(err, "get %s", key)
}

// GetObjectRange reads length bytes of the object's file from off with a
// ranged media download.
func (c *Client) GetObjectRange(ctx context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	// Resolve the key and clamp the range to the file.
	fld, file, err := c.lookupFile(ctx, key)
	if err != nil {
		return nil, err
	}
	size := file.size()
	if off >= size || length <= 0 {
		return []byte{}, nil
	}
	end := min(off+int64(length), size)

	// Download the range, retrying until it reads whole.
	var out []byte
	err = c.retry(ctx, func() error {
		var err error
		out, err = c.readRange(ctx, file.ID, off, end)
		return err
	})
	if errors.Is(err, block_store_s3.ErrNotFound) {
		c.forgetFile(fld, file)
	}
	return out, errors.Wrapf(err, "get range of %s", key)
}

// ListObjects calls fn with the key and size of every object below prefix,
// in key order. It reads each folder whole, a page of listPageSize files at a
// time, and refreshes the folder's cached files from the listing.
func (c *Client) ListObjects(ctx context.Context, bucket, prefix string, fn func(key string, size int64) error) error {
	// Find the folder of the prefix; a missing folder holds nothing.
	dir, namePrefix := "", prefix
	if i := strings.LastIndexByte(prefix, '/'); i >= 0 {
		dir, namePrefix = prefix[:i], prefix[i+1:]
	}
	fld, err := c.resolveFolder(ctx, dir, false)
	if err != nil || fld == nil {
		return err
	}

	// Collect the objects of the folder and the matching folders below it.
	type object struct {
		key  string
		size int64
	}
	var objects []object
	err = c.walkFolder(ctx, dir, fld, namePrefix, func(key string, size int64) {
		objects = append(objects, object{key, size})
	})
	if err != nil {
		return errors.Wrapf(err, "list %s", prefix)
	}

	// Report them in key order.
	slices.SortFunc(objects, func(a, b object) int { return strings.Compare(a.key, b.key) })
	for _, o := range objects {
		if err := fn(o.key, o.size); err != nil {
			return err
		}
	}
	return nil
}

// DeleteObject refuses: a Drive backup never deletes.
func (c *Client) DeleteObject(ctx context.Context, bucket, key string) error {
	return errors.Wrapf(ErrDeleteRefused, "delete %s", key)
}

// getMedia sends one download of a file's content with the Range header
// rng, unless empty.
func (c *Client) getMedia(ctx context.Context, id, rng string) (*http.Response, error) {
	// Build the alt=media request.
	req, err := http.NewRequest(http.MethodGet, c.filesURL+"/"+url.PathEscape(id)+"?alt=media&supportsAllDrives=true", nil)
	if err != nil {
		return nil, err
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}

	// Send it.
	return c.send(ctx, false, req)
}

// readRange downloads the bytes [off, end) of a file. A server that ignores
// the range answers the whole file, which is skipped to off.
func (c *Client) readRange(ctx context.Context, id string, off, end int64) ([]byte, error) {
	// Request the range.
	resp, err := c.getMedia(ctx, id, "bytes="+strconv.FormatInt(off, 10)+"-"+strconv.FormatInt(end-1, 10))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// Skip to the range in a whole-file answer.
	if resp.StatusCode == http.StatusOK {
		if _, err := io.CopyN(io.Discard, resp.Body, off); err != nil {
			return nil, c.readError(ctx, err)
		}
	}

	// Read the range whole.
	buf := make([]byte, end-off)
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		return nil, c.readError(ctx, err)
	}
	return buf, nil
}
