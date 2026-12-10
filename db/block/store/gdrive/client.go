// Package block_store_gdrive stores the objects of a block_store_s3.PackStore
// as files in a Google Drive folder through the Drive v3 REST API.
//
// A Client holds one root folder. Each slash segment of a key before the last
// names a folder below it, created on first write, and the last names the
// file. Uploads of up to one chunk go in one multipart request; larger ones go
// through a resumable session in chunks, so a file becomes visible only once
// its upload completes. Each file carries its key, size, MD5 and SHA-256 in
// its appProperties. Drive allows several files of one name, as a retried
// create whose reply was lost leaves, so a key resolves to the newest file
// whose size and MD5 match its appProperties and ignores the rest.
//
// Backups made through a Client never delete: DeleteObject refuses.
package block_store_gdrive

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"golang.org/x/time/rate"
)

// DefaultEndpoint is the Google APIs base URL.
const DefaultEndpoint = "https://www.googleapis.com"

// DefaultChunkSize is the resumable upload chunk and the largest object sent
// in one multipart request.
const DefaultChunkSize = 8 << 20

// ChunkUnit is the multiple Drive requires of every resumable chunk but the
// last.
const ChunkUnit = 256 << 10

// Default retry bounds: the first backoff, the longest, and the attempts of
// one operation.
const (
	DefaultMinBackoff  = 250 * time.Millisecond
	DefaultMaxBackoff  = 32 * time.Second
	DefaultMaxAttempts = 10
)

// folderMimeType is the MIME type of a Drive folder.
const folderMimeType = "application/vnd.google-apps.folder"

// listPageSize is the largest page files.list returns.
const listPageSize = 1000

// fileFields are the file fields the client reads, and listFields the fields
// of a listing page.
const (
	fileFields = "id,name,mimeType,size,md5Checksum,appProperties,createdTime"
	listFields = "nextPageToken,files(" + fileFields + ")"
)

// The appProperties each uploaded file carries.
const (
	propKey    = "swKey"
	propSize   = "swSize"
	propMD5    = "swMd5"
	propSHA256 = "swSha256"
)

// Config configures a Client.
type Config struct {
	// RootFolderID is the Drive folder holding every object.
	RootFolderID string
	// Credential names the OAuth credential the client calls with. Clients
	// with one Credential share one pacer. Empty gives the client a pacer of
	// its own.
	Credential string
	// Token returns the OAuth access token each request carries. Nil sends
	// none, for an HTTPClient that authorizes its requests itself.
	Token func(ctx context.Context) (string, error)
	// Unauthorized, when set, is called with the access token of a request
	// Drive answered 401, so Token refreshes it. The client then retries the
	// call, which ends when the refresh fails.
	Unauthorized func(accessToken string)
	// Endpoint is the API base URL. Empty uses DefaultEndpoint.
	Endpoint string
	// HTTPClient sends the requests. Nil uses http.DefaultClient.
	HTTPClient *http.Client
	// ChunkSize is the resumable upload chunk and the largest multipart
	// upload. Zero uses DefaultChunkSize. It must be a multiple of ChunkUnit.
	ChunkSize int
	// MinBackoff, MaxBackoff and MaxAttempts bound the retries of one
	// operation. Zero uses the defaults.
	MinBackoff, MaxBackoff time.Duration
	MaxAttempts            int
}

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

	// mtx guards folders and lookups.
	mtx sync.Mutex
	// folders holds the known folders by slash path below the root, the root
	// at "".
	folders map[string]*folder
	// lookups holds the folder resolutions in flight by path.
	lookups map[string]*folderLookup
}

// NewClient builds a client of the root folder.
func NewClient(conf Config) (*Client, error) {
	// Check the root folder and the chunk size.
	if conf.RootFolderID == "" {
		return nil, errors.New("google drive root folder id is empty")
	}
	chunk := conf.ChunkSize
	if chunk == 0 {
		chunk = DefaultChunkSize
	}
	if chunk <= 0 || chunk%ChunkUnit != 0 {
		return nil, errors.Errorf("google drive chunk size %d is not a positive multiple of %d", chunk, ChunkUnit)
	}

	// Fill in the defaults and cache the root folder.
	endpoint := strings.TrimSuffix(conf.Endpoint, "/")
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	httpClient := conf.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	c := &Client{
		http:         httpClient,
		token:        conf.Token,
		unauthorized: conf.Unauthorized,
		pacer:        pacerFor(conf.Credential),
		filesURL:     endpoint + "/drive/v3/files",
		uploadURL:    endpoint + "/upload/drive/v3/files",
		chunkSize:    chunk,
		minBackoff:   cmpOr(conf.MinBackoff, DefaultMinBackoff),
		maxBackoff:   cmpOr(conf.MaxBackoff, DefaultMaxBackoff),
		maxAttempts:  cmpOr(conf.MaxAttempts, DefaultMaxAttempts),
		folders:      map[string]*folder{"": {id: conf.RootFolderID}},
		lookups:      make(map[string]*folderLookup),
	}
	return c, nil
}

// cmpOr returns v when positive and def otherwise.
func cmpOr[T int | time.Duration](v, def T) T {
	if v > 0 {
		return v
	}
	return def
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

// splitKey splits a key into its folder path and file name.
func splitKey(key string) (dir, name string, err error) {
	// Refuse empty segments, which name no folder or file.
	if key == "" || slices.Contains(strings.Split(key, "/"), "") {
		return "", "", errors.Errorf("google drive key %q has an empty segment", key)
	}

	// Split at the last slash.
	dir, name = path.Split(key)
	return strings.TrimSuffix(dir, "/"), name, nil
}

// _ is a type assertion
var _ block_store_s3.ObjectStore = (*Client)(nil)
